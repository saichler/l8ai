# Session handoff — 2026-12-17

Resume with: `claude --resume 3f1c330f-e9c1-4135-82a8-ae2ab8d3a9c0` (also in `l8ai/resume`).

## Rules from the user (still in force)

- No change to framework code (l8bus, l8orm, l8web, l8utils, l8types, l8secure,
  l8services, l8srlz, l8reflect, l8ql, l8common, probler vnet main) without an
  explicit yes. Proposals are shown as **full functions**, then wait.
- Never test new code on the live 3-node cluster (~/admin.conf) without asking.
  Test on the local kind cluster.
- Run the mechanics (vendor, build, commit, push) without asking. Always commit and push.
- Explain in plain language.

## Done and pushed

| Repo | Commit | What |
|---|---|---|
| l8types | 3a39fe8 | `L8CsvExportRequest.query` (optional L8Query) |
| l8utils | 2cec34c | `go/utils/flatten`: struct → dot-path columns (`deviceInfo.hostname`) |
| l8services | 216149e | csvexport uses the query (filter, columns, limit, AaaId); limit parsed before l8ql |
| l8ai | 325acb9 | agent `export_csv` goes through the CsvExport service |
| l8opensim | 6630c4c | llmsim: cycled chats map back into the recording; one-word-apart match (Nokia vs Cisco) |
| l8secure | 4ba6818 | probler.json: providers `testllm` (llama.cpp) and `testllm-vllm`, profiles `llamacpp` and `vllm` |
| probler | 6b5dc32 | e2e: `PROBLER_LLM=vllm|llamacpp` picks the profile and the answer timeout (600s / 240s) |

- llmsim image rebuilt and redeployed on the live cluster (namespace llmsim).
- Live 700-user run after the fixes (k8s18, results in
  `probler/go/scale/tanto/results/k8s18-s700-llmsim-near-match-20261215`):
  0 timeouts, 0 errors, no export got the polling-targets answer. It is marked
  FAIL only because p99 is 22.7s against the 5s bar.
- vLLM server was restarted with `--enable-auto-tool-choice --tool-call-parser openai`;
  before that, chat completions dropped tool calls and Tanto posted blank answers.

## E2E on kind (last full run, PROBLER_LLM=vllm)

333 passed, 3 failed, 1 flaky. The kind cluster `probler` was running; it is gone
after a restart: `probler/k8s/kind-start.sh` brings it back. The `vllm`/`llamacpp`
profiles were added to that cluster through the API; a fresh cluster gets them only
from a security image built with the new probler.json, so either rebuild images or
POST them again to `/probler/79/LlmProv` and `/probler/79/LlmProf`.

Failures:
1. **Targets confirmation box** (`11-inventory-targets`): a click on the confirm box
   sometimes doesn't take (Cancel stayed open in run 1; Delete didn't delete in run 2).
2. **Session ended mid-test** (`20-theme-and-permissions`): the
   `error-before-logout-overlay` covered the page.
3. **API key hash leak** (`32-api-keys`): the created key record carries `secretHash`.

User's order: do #3 first, then investigate #1 and #2.

## #3 — "secret" decorator: plan, waiting for 2 answers

Findings:
- GET already blanks the hash through the `apikey-hash` deny rule in probler.json.
- The leak is the **websocket push**: `ApiKeyService.PostMessage` (l8secure
  `go/secure/provider/ApiKeyService.go`) puts Key and SecretHash in the record so the
  client gets the key in the push; `l8web/go/web/server/WebSocketManager.go`
  `OnNotification` marshals the whole record to the browser.
- The key check (`getApiKey` → `h.Get` locally) does not go through
  ServiceManager.Handle, so it keeps the hash.

Plan:
1. l8types: `decorators.proto` `bool secret = 50816;`, `reflect.proto` `Secret = 12;`, regenerate, test.
2. l8reflect: `modeldecorators.go` collects Secret (error if also a key field);
   new `helping/secret.go` with `HasSecrets(node)` and `StripSecrets(node, elem)`
   (nested, lists, maps, like `CopyOperational`); tests.
3. l8services `manager/ServiceManager.go`: in `Handle` and `TransactionHandle`, for
   GET with an aaaId, clone (only types with secrets) and strip, before ScopeView.
4. l8web `OnNotification`: strip secrets from the pushed record (always: pushes go to users).
5. l8secure `secure.proto`: `secret_hash` gets `(l8reflect.secret) = true`; keep the deny rule for now.
6. Vendor in order l8types → l8reflect → l8services, l8web → l8secure → probler; unit tests; commit, push.
7. Kind only: rebuild images, `32-api-keys` spec, then the full suite.

Open questions to the user:
1. Include step 4 (strip from live pushes)? Recommended yes — it is the actual leak.
2. "Has an aaaId": same test as ScopeView (`len >= 36 && aaaid[35] != 0`, recommended) or plain non-empty?

## Other open items

- l8ai: when the model returns an empty answer, Tanto posts a blank message and logs
  nothing. Offered a fix (show an error); not approved yet.
- probler has 3 uncommitted e2e files from Dec 10 (`e2e/fixtures/chatapi.ts`,
  `e2e/fixtures/chatstore.ts`, `e2e/tests/stack/01-chat-stack.spec.ts`), not ours; left alone.
- Untracked `go.mod`/`go.sum`/`vendor` in several repos are intentional; not committed.
