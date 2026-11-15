# Official OpenAI API-key screenshot Files

The common screenshot upload adapter recognizes exactly `https://api.openai.com` and `https://api.openai.com/v1`. It does not infer support from model names, recognize third-party OpenAI-compatible endpoints, or reuse Codex subscription credentials.

The adapter sends normalized PNG screenshots (at most 20 MiB per common-store variant) to `POST https://api.openai.com/v1/files` using multipart `purpose=vision`, `expires_after[anchor]=created_at`, and `expires_after[seconds]=3600`. The selected-auth executor callback must retain the selected credential's Bearer token and multipart Content-Type after custom headers and reject redirects. Upload errors do not include response bodies or image bytes; complete JSON responses are bounded to 64 KiB.

The executor must choose the native Responses protocol before translation, then invoke `PrepareOpenAIFilePayload` before final user payload rules and read-only file validation. Inference uses `POST https://api.openai.com/v1/responses` with `input_image.file_id`; flat Chat image file parts are not the official OpenAI Responses representation. Response translation must use the actual Responses wire protocol. Repeated references deduplicate within one execution attempt, and upstream IDs are permitted only in that attempt's fresh context. No inline fallback or cross-attempt upload cache is provided.

References: [Files upload](https://developers.openai.com/api/reference/resources/files/methods/create), [Vision file-ID example](https://developers.openai.com/api/docs/guides/images-vision), and [official SDK expiry parameters](https://github.com/openai/openai-python/blob/main/src/openai/types/file_create_params.py).
