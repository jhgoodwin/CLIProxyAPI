# DeepSeek screenshot Files

OpenAI-compatible credentials targeting exactly `https://api.deepseek.com` or `https://api.deepseek.com/v1` support the common proxy screenshot Files flow. Provider names and model aliases do not enable uploads for other endpoints. Select a vision-capable upstream model; the official vision guide currently documents `deepseek-flash`.

The executor uploads principal-authorized normalized screenshots only after credential selection, using that credential's API key, custom headers, and configured proxy. It sends multipart `POST https://api.deepseek.com/files` with `purpose=user_data`, `expires_after[anchor]=created_at`, and `expires_after[seconds]=3600` (one-hour expiry), then references the returned `file-api-*` identifier in Chat Completions as `{"type":"file","file_id":"..."}`. Responses `input_image.file_id` references are preserved during Chat translation, including structured tool outputs. Responses `input_file` documents remain distinct from screenshots.

Uploads and permitted upstream identifiers are scoped to one execution attempt. Final user payload rules run after upload and reference rewriting; read-only validation rejects unresolved or changed references and inline/URL images in hosted-file requests. Filtering a file reference does not restore it. Unsupported compatibility endpoints fail closed without an inline fallback. Local token counting never uploads files and rejects unresolved references. No upstream file deletion or cross-attempt upload cache is provided.

The upstream Files API accepts JPEG, PNG, GIF, and WebP up to 64 MiB. Common proxy screenshot normalization may enforce smaller limits. Upstream upload errors are reported without response bodies or image bytes. Upload responses must be a single JSON document no larger than 64 KiB. Hosted-file upload and inference requests reject redirects; selected Bearer authorization and transport Content-Type cannot be replaced by custom headers. Other custom headers remain supported.

Official documentation: [Upload File](https://api-docs.deepseek.com/api/create-file) and [Vision](https://api-docs.deepseek.com/guides/vision).
