package api

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/anthropicfiles"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/codexvideo"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/files"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/openai"
	log "github.com/sirupsen/logrus"
)

func (s *Server) setupSharedFiles() *files.Handler {
	handler := s.filesHandler
	if handler == nil {
		handler = files.NewHandler(nil, s.cfg)
		s.filesHandler = handler
	}
	if s.cfg == nil || (!s.cfg.Files.Enabled && !s.cfg.CodexFilesPrototype.Enabled) || s.filesStore != nil {
		handler.UpdateConfig(s.cfg, s.filesStore)
		return handler
	}
	handler.UpdateConfig(s.cfg, nil)
	cfg := s.cfg.Files
	root := cfg.StorageDir
	if root == "" {
		root = "files"
	}
	if !filepath.IsAbs(root) {
		root = filepath.Join(filepath.Dir(s.configFilePath), root)
	}
	maxFiles := cfg.MaxFiles
	if !cfg.Enabled && maxFiles <= 0 {
		_, maxFiles, _ = s.cfg.CodexFilesPrototype.Limits()
	}
	store, err := anthropicfiles.Open(root, maxFiles, cfg.MaxStorageBytes)
	if err != nil {
		log.Error("Shared Files storage unavailable: private persistent storage initialization failed")
		return handler
	}
	s.filesStore, s.handlers.SharedFiles = store, store
	handler.UpdateConfig(s.cfg, store)
	s.filesCleanupStop = make(chan struct{})
	interval := cfg.CleanupIntervalSeconds
	if interval <= 0 {
		interval = 300
	}
	stop := s.filesCleanupStop
	go func() {
		ticker := time.NewTicker(time.Duration(interval) * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if store.Cleanup() != nil {
					log.Error("Shared Files cleanup failed")
				}
			}
		}
	}()
	return handler
}

// Native Anthropic credentials enter the same frontend authentication pipeline.
// Files authentication errors use the representation negotiated by Files headers.
func canonicalAPIAuthMiddleware(manager *sdkaccess.Manager) gin.HandlerFunc {
	ordinary := AuthMiddleware(manager)
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		isFiles := path == "/v1/files" || strings.HasPrefix(path, "/v1/files/")
		isMessages := path == "/v1/messages" || path == "/v1/messages/count_tokens"
		if (isFiles || isMessages) && c.GetHeader("Authorization") == "" && c.GetHeader("X-Api-Key") != "" {
			c.Request.Header.Set("Authorization", "Bearer "+c.GetHeader("X-Api-Key"))
		}
		if !isFiles {
			ordinary(c)
			return
		}
		if manager != nil {
			result, err := manager.Authenticate(c.Request.Context(), c.Request)
			if err != nil {
				files.AuthenticationError(c, err.HTTPStatusCode(), err.Message)
				return
			}
			if result != nil {
				c.Request = c.Request.WithContext(sdkaccess.WithAuthenticatedPrincipal(c.Request.Context(), result.Principal))
				c.Set("userApiKey", result.Principal)
				c.Set("accessProvider", result.Provider)
				if len(result.Metadata) > 0 {
					c.Set("accessMetadata", result.Metadata)
				}
			}
		}
		if strings.TrimSpace(sdkaccess.AuthenticatedPrincipal(c.Request.Context())) == "" {
			files.AuthenticationError(c, http.StatusUnauthorized, "authenticated principal required")
			return
		}
		c.Next()
	}
}

type filesUploadKind uint8

const (
	filesUploadUnrecognized filesUploadKind = iota
	filesUploadImage
	filesUploadMP4
)

const (
	filesClassifyMultipartOverhead int64 = 1 << 20
	filesClassifyMaxParts                = 64
)

type replayReadCloser struct {
	io.Reader
	io.Closer
}

type replayErrorReader struct{ err error }

func (r replayErrorReader) Read([]byte) (int, error) { return 0, r.err }

func (s *Server) filesUploadClassifyLimit(cfg *config.Config) int64 {
	var limit int64
	if cfg != nil && (cfg.Files.Enabled || cfg.CodexFilesPrototype.Enabled) {
		maxUpload := anthropicfiles.MaxUploadBytes
		if cfg.CodexFilesPrototype.Enabled {
			maxUpload, _, _ = cfg.CodexFilesPrototype.Limits()
		}
		if candidate := maxUpload + 65536; candidate > limit {
			limit = candidate
		}
	}
	if cfg != nil && cfg.CodexVideo {
		if candidate := codexvideo.DefaultMaxFileBytes + filesClassifyMultipartOverhead; candidate > limit {
			limit = candidate
		}
	}
	if limit == 0 {
		limit = anthropicfiles.MaxUploadBytes + 65536
	}
	if maxBody := s.maxRequestBodyBytes(); maxBody > 0 && maxBody < limit {
		limit = maxBody
	}
	return limit
}

func looksLikeImageData(data []byte) bool {
	if len(data) >= 8 && bytes.Equal(data[:8], []byte("\x89PNG\r\n\x1a\n")) {
		return true
	}
	if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff {
		return true
	}
	if len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a") {
		return true
	}
	return len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP"
}

func looksLikeMP4Data(data []byte) bool {
	return len(data) >= 8 && string(data[4:8]) == "ftyp"
}

func classifyFilesUploadBody(body []byte, contentType string) (filesUploadKind, filesUploadKind) {
	mediaType, params, errMedia := mime.ParseMediaType(contentType)
	if errMedia != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return filesUploadUnrecognized, filesUploadUnrecognized
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for partIndex := 0; partIndex < filesClassifyMaxParts; partIndex++ {
		part, errPart := reader.NextPart()
		if errors.Is(errPart, io.EOF) {
			return filesUploadUnrecognized, filesUploadUnrecognized
		}
		if errPart != nil {
			return filesUploadUnrecognized, filesUploadUnrecognized
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		data, errRead := io.ReadAll(io.LimitReader(part, int64(len(body))))
		_ = part.Close()
		if errRead != nil || len(data) == 0 {
			return filesUploadUnrecognized, filesUploadUnrecognized
		}
		if _, errImage := anthropicfiles.ValidateImage(data); errImage == nil {
			return filesUploadImage, filesUploadImage
		}
		if codexvideo.ValidateMP4(data) == nil {
			return filesUploadMP4, filesUploadMP4
		}
		switch {
		case looksLikeMP4Data(data):
			return filesUploadUnrecognized, filesUploadMP4
		case looksLikeImageData(data):
			return filesUploadUnrecognized, filesUploadImage
		default:
			return filesUploadUnrecognized, filesUploadUnrecognized
		}
	}
	return filesUploadUnrecognized, filesUploadUnrecognized
}

func sniffFilesUploadKind(r *http.Request) (filesUploadKind, io.ReadCloser) {
	if r == nil || r.Body == nil || r.Body == http.NoBody {
		return filesUploadUnrecognized, nil
	}
	mediaType, params, errMedia := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if errMedia != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return filesUploadUnrecognized, nil
	}
	original := r.Body
	var captured bytes.Buffer
	reader := multipart.NewReader(io.TeeReader(original, &captured), params["boundary"])
	replay := func() io.ReadCloser {
		buf := captured.Bytes()
		if len(buf) == 0 {
			return original
		}
		return &replayReadCloser{Reader: io.MultiReader(bytes.NewReader(append([]byte(nil), buf...)), original), Closer: original}
	}
	for partIndex := 0; partIndex < filesClassifyMaxParts; partIndex++ {
		part, errPart := reader.NextPart()
		if errPart != nil {
			return filesUploadUnrecognized, replay()
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		contentType := strings.ToLower(strings.TrimSpace(part.Header.Get("Content-Type")))
		head := make([]byte, 32)
		n, errRead := io.ReadFull(part, head)
		if errRead != nil && !errors.Is(errRead, io.ErrUnexpectedEOF) && !errors.Is(errRead, io.EOF) {
			return filesUploadUnrecognized, replay()
		}
		head = head[:n]
		switch {
		case looksLikeImageData(head):
			return filesUploadImage, replay()
		case looksLikeMP4Data(head):
			return filesUploadMP4, replay()
		case strings.HasPrefix(contentType, "video/"):
			return filesUploadMP4, replay()
		case strings.HasPrefix(contentType, "image/"):
			return filesUploadImage, replay()
		default:
			return filesUploadUnrecognized, replay()
		}
	}
	return filesUploadUnrecognized, replay()
}

func (s *Server) filesUploadHandler(filesHandlers *files.Handler, videoHandler *openai.OpenAIResponsesAPIHandler) gin.HandlerFunc {
	return func(c *gin.Context) {
		cfg := s.getConfig()
		filesEnabled := cfg != nil && (cfg.Files.Enabled || cfg.CodexFilesPrototype.Enabled)
		videoEnabled := cfg != nil && cfg.CodexVideo
		if !videoEnabled {
			filesHandlers.Upload(c)
			return
		}
		if !filesEnabled {
			videoHandler.UploadVideo(c)
			return
		}
		kind, replay := sniffFilesUploadKind(c.Request)
		if replay != nil {
			c.Request.Body = replay
		}
		switch kind {
		case filesUploadImage:
			filesHandlers.Upload(c)
		case filesUploadMP4:
			videoHandler.UploadVideo(c)
		default:
			filesHandlers.Upload(c)
		}
	}
}

func (s *Server) filesDeleteHandler(filesHandlers *files.Handler, videoHandler *openai.OpenAIResponsesAPIHandler) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("file_id")
		cfg := s.getConfig()
		filesEnabled := cfg != nil && (cfg.Files.Enabled || cfg.CodexFilesPrototype.Enabled)
		videoEnabled := cfg != nil && cfg.CodexVideo
		switch {
		case anthropicfiles.ValidIDFormat(id):
			filesHandlers.Delete(c)
		case codexvideo.IsValidFileID(id):
			videoHandler.DeleteVideo(c)
		case filesEnabled:
			filesHandlers.Delete(c)
		case videoEnabled:
			videoHandler.DeleteVideo(c)
		default:
			filesHandlers.Delete(c)
		}
	}
}
