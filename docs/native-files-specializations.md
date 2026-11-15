# Native compatibility Files

Official OpenAI screenshot generation requires a selected API key and an exact HTTPS `api.openai.com` base with an empty path or `/v1`. The Files specialization uploads PNG screenshots with purpose `vision` and one-hour retention, then delegates to the original compatibility executor using native Responses translation and `/v1/responses`. Codex OAuth is not accepted or reused.

NVIDIA screenshot generation requires the exact `nvidia/vila` model and either `https://integrate.api.nvidia.com/v1` or `https://ai.api.nvidia.com/v1/vlm/nvidia/vila`. The specialization reserves an NVCF asset, uploads the PNG to the validated signed S3 URL without bearer credentials, and delegates Chat-compatible translation to the original executor. Final transport selects the VILA endpoint and derives the bounded asset-reference header from final attempt-owned references.

Both specializations prepare source references before SDK translation and thinking configuration. Original payload rules run once after preparation. Final validation never restores removed images, changes the body, or retries generation; it rejects credential, destination, ownership, placement, and NVIDIA model violations. Unprotected requests retain the original execution route. Compact, image-generation, WebSocket and token-count operations do not support screenshot Files.
