# Codex Sol fast model

Codex subscriptions whose model catalog includes `gpt-6.1-sol` also expose a separate `gpt-6.1-sol-fast` entry. No alias configuration is required.

| Client model | Upstream model | Service tier |
| --- | --- | --- |
| `gpt-6.1-sol` | `gpt-6.1-sol` | Unchanged; determined by the request |
| `gpt-6.1-sol-fast` | `gpt-6.1-sol` | `priority` |

For example, send a Responses request with:

```json
{
  "model": "gpt-6.1-sol-fast",
  "input": "Review this change."
}
```

The fast entry clones the base model's capabilities and limits, including its native Codex client metadata. It is derived whenever the catalog is loaded, so model metadata refreshes retain the variant. Plans without the base model do not gain access through this entry.

The runtime resolves the fast name to the real upstream model and selects priority before final user payload rules. This applies to HTTP, streaming, WebSocket, compact, and token-count preparation. Reasoning suffixes such as `gpt-6.1-sol-fast(high)` remain supported. For subscription requests, the routing hint reflects the resolved upstream model and final service tier.

Explicit operator payload overrides and filters retain final precedence. To match both normal Codex and compact Responses requests, omit the payload rule's `protocol` restriction (compact uses the Responses output protocol).

Build and restart the proxy with the updated code, then refresh your client's model list. Selecting the fast entry requests priority; actual availability, quota consumption, and speed remain controlled by the upstream subscription service.
