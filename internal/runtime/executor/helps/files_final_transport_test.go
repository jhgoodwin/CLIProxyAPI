package helps

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestFileInferenceTransportValidatesCompressedFinalPayload(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		t.Run(map[bool]string{true: "owned", false: "unowned"}[allowed], func(t *testing.T) {
			body := []byte(`{"input":[{"role":"user","content":[{"type":"input_image","file_id":"remote"}]}]}`)
			encoder, err := zstd.NewWriter(nil)
			if err != nil {
				t.Fatal(err)
			}
			wire := encoder.EncodeAll(body, nil)
			if err := encoder.Close(); err != nil {
				t.Fatal(err)
			}
			ctx := WithFileRequest(context.Background(), &FileRequest{Local: true, Allowed: map[string]bool{"remote": allowed}})
			sent := false
			client := FileInferenceClient(ctx, &http.Client{Transport: nativeFilesTransport(func(r *http.Request) (*http.Response, error) {
				sent = true
				got, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Equal(got, wire) || r.Header.Get("Content-Encoding") != "zstd" {
					t.Fatal("validation changed compressed transport framing")
				}
				return nativeFilesReply("{}"), nil
			})}, func(_ *http.Request, final []byte) error {
				if !bytes.Equal(final, body) {
					t.Fatal("protector did not receive final business JSON")
				}
				return nil
			})
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", bytes.NewReader(wire))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Encoding", "zstd")
			response, err := client.Do(req)
			if response != nil {
				_ = response.Body.Close()
			}
			if sent != allowed || (err == nil) != allowed {
				t.Fatalf("sent=%v allowed=%v err=%v", sent, allowed, err)
			}
		})
	}
}
