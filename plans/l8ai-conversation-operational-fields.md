# Plan: the conversation's per-message fields become operational

**Status: approved 2026-12-04 (D1 (a), D2 skip and log, D3 out of scope). Claude runs every step: bindings, vendoring, builds, images, KIND, commits and pushes.**

## 1. Goal
At 7.5K users the chat-orm conversation saves fell behind (`s7500-20261202`: 90,076 conversations, the last ~30K
reached the database 12 minutes after the load stopped, ~42 conversations/s, chat-orm at ~0.3 cores). Most of those
writes are the header PATCH the chat pod sends for every conversation that got a message in the last second
(`chat/writebehind.go`): about 425-850 PATCHes/s at 425 turns/s, plus a full PUT of every conversation 5 minutes
after its read positions change. All of them go through the one `ChatOrmGroup` leader, one batch at a time.

The fields that make those writes necessary change with every message. They become **operational**
(`l8reflect/plans/operational-decorator.md`): the ORM never writes them, and the chat pod, which holds the live
conversation, rebuilds them when it loads a conversation. After this plan the conversation table is written only when
a conversation is created, its members, title, LLM profile or summary change, or it changes owner.

## 2. The fields

| Field | Changes on | Rebuilt on load from |
|---|---|---|
| `last_seq` | every message (`conversation.go:84`) | the highest `seq` of the conversation's messages, over every `ChatMsgDb` area (4.3) |
| `last_message_at` | every message | that newest message's `sent_at`; `created_at` when there are no messages |
| `last_preview` | every message | `preview(newest message)`; empty when there are no messages |
| `members[].last_read_seq` | every message (the sender), and every read in the browser (`conversations.go:309`) | decision D1 |
| `agent_state` | start and end of every Tanto turn (`agentturn.go:67`, `:110`) | IDLE for a Tanto conversation, RUNNING with an orphan turn when the newest message is a user's unanswered message (4.4) |
| `agent_turn_id` | start and end of every Tanto turn | the orphan turn's ID (4.4), else empty |
| `notif_seq` | every message and header change | already reset to 0 on load (`instance.go:151`). Today the ORM callback zeroes it (`ChatCnvDbServiceCallback.go:38`); the decorator replaces that |
| `expected_summary_up_to_seq` | a compaction request only (compare-and-set) | never needed after the request |

Stay persisted: `conversation_id`, `peer_kind`, `peer_key`, `group_id`, `title`, `created_by`, `created_at`, the
member list (`members[].user_id`, `joined_at`), `llm_profile_id`, `summary`, `summary_up_to_seq`, `audit_info`,
`owner_pod`.

## 3. Today

### Header writes (l8ai `go/ai/chat`)
| Trigger | Code | Write |
|---|---|---|
| New conversation | `createConversation` → `writer.members` (`conversations.go:246`) | PUT, full, at the next flush |
| User message, Tanto reply | `postUserMessage` / `postAgentMessage` → `publishHeader` (`messagewrite.go:107`, `:138`) | PATCH, header without members, at the next flush |
| Turn failed | `failTurn` → `publishHeader` (`agentturn.go:124`) | PATCH |
| Read position, title, LLM profile | `updateConversation` → `publishHeader` (`conversations.go:322`) | PATCH |
| Compaction | `applyCompaction` → `publishHeader` (`conversations.go:343`) | PATCH |
| Group members changed | `updateGroupMembers` → `publishHeader` + `writer.members` (`conversations.go:379`) | PUT |
| Owner changed (router assignment) | `assignWorker` → `writer.header` (`lifecycle.go:76`) | PATCH |
| Read positions waiting 5 minutes | `takeDirty` (`writebehind.go`, `MembersFlushInterval`) | PUT, full |
| Rebalance release | `release` (`release.go`) | PUT, full, `ownerPod=""`, awaited |

`publishHeader` (`instance.go:163`) marks the conversation dirty for every change except a new one; the flush
coalesces a conversation's changes to one write per second. A PATCH carries every non-empty field of the header, so a
PATCH is a database write even when only per-message fields changed.

### Header loads
| Path | Code | Then |
|---|---|---|
| Restart: reclaim by `ownerPod` | `reclaim` (`reclaim.go`) | `takeOwnership` |
| Router assignment (lost pod) | `assignWorker` → `loadHeader` (`lifecycle.go`, `ormread.go`) | `takeOwnership` |
| Rebalance: the new owner | the same `assignWorker` path, after the old owner's release PUT | `takeOwnership` |

`takeOwnership` → `messageStore.takeOver` (`messageload.go:149`) reads the message window from **this instance's own**
`ChatMsgDb` area, skipped when `LastSeq` is 0. A message gets `seq = header.LastSeq + 1` (`messagewrite.go:159`).

### Message areas
Each chat pod saves its messages to its own area (`msgArea` = its replica number), which only the chat-orm replica
with the same number provides (`instance.go:85`, `writebehind.go:76`). A conversation that moved keeps its earlier
messages in the old owner's area (limit 13 of probler `plans/chat-message-replicas.md`). The areas in use are listed in
the health records (`L8Health.Services.ServiceToAreas["ChatMsgDb"]`), which `aicommon.Participants` already reads.

### Readers of the fields
- The chat pods' own memory: `peers.go` (unread, preview, order), `sync.go` (`notif_seq`), the turn code.
- l8ui `l8chat`: `lastPreview` (`l8chat-convlist.js:54`, `l8chat-sidebar.js`), unread from `lastSeq` vs
  `lastReadSeq` (`l8chat-core-store.js:50`), `agentState` (`l8chat-thread.js:114`). All of it comes from the chat pods,
  never from chat-orm.
- The agent reads conversations from the router (`agent/turn/fetch.go:45`), not from chat-orm.
- Nothing else reads `ChatConversation` from chat-orm.

## 4. Design

### 4.1 Model (l8ai `proto/l8ai.proto`)
```proto
import "decorators.proto";

message ChatMember {
  string user_id = 1;
  int64 last_read_seq = 2 [(l8reflect.operational) = true];
  int64 joined_at = 3;
}
message ChatConversation {
  ...
  int64 last_seq = 8 [(l8reflect.operational) = true];
  int64 last_message_at = 9 [(l8reflect.operational) = true];
  string last_preview = 10 [(l8reflect.operational) = true];
  ...
  ChatAgentState agent_state = 15 [(l8reflect.operational) = true];
  string agent_turn_id = 16 [(l8reflect.operational) = true];
  ...
  int64 notif_seq = 18 [(l8reflect.operational) = true];
  int64 expected_summary_up_to_seq = 19 [(l8reflect.operational) = true];
}
```
`make-bindings.sh` already downloads `decorators.proto`; its last `sed` rewrites the `./types/l8reflect` import only in
`./types/l8aitest`, and must also cover `./types/l8ai`. No field number or type changes, so the wire format is the
same.

### 4.2 Write-behind: only persisted changes are written (l8ai `chat`)
- `publishHeader(c, isNew)` becomes `publishHeader(c, change)`, with `change` one of:
  - `headerNew`: push only (today's `isNew`);
  - `headerLive`: push only. Messages, turn start and end, read positions;
  - `headerPersist`: push, and `writer.header` (PATCH). Title, LLM profile, compaction, owner.
- Each call site in section 3 passes its kind. `updateConversation` passes `headerPersist` only when the title or
  profile changed, `headerLive` when only a read position moved.
- `MembersFlushInterval`, `writeBehind.pending` and the 5-minute PUT are removed: they exist only for the read
  positions. `writer.members` (PUT now) stays for new conversations and member changes.
- The ORM drops the operational columns from every PUT and PATCH that is still sent (l8orm `convertTo`), so no
  operational value reaches the database from the release PUT either.

### 4.3 Rebuilding the fields on load (l8ai `chat`, `common`)
- `aicommon.MessageAreas(res) []byte`: the `ChatMsgDb` areas of the health records that are up, reusing the record
  walk of `Participants` (one helper behind both, section 7).
- `Instance.newestMessage(conversationId) (*l8ai.ChatMessage, error)`: sends
  `select * from ChatMessage where conversationId=<id> sort-by seq descending limit 1 page 0` to every area in
  parallel (`vnic.Request("", ChatMsgDb, area, GET, ...)`, as `readMessages` does for its own area) and returns the
  message with the highest `seq`, or nil. **An area that is listed but does not answer is an error**: the load fails and
  is retried, as reclaim and assignment already retry. An area that is not listed at all is skipped (decision D2).
- `Instance.rebuildHeader(h)`, called by `takeOwnership` before `takeOver`, for every load path (reclaim, assignment,
  rebalance); a conversation created in this pod is not rebuilt:
  - from the newest message: `LastSeq`, `LastMessageAt`, `LastPreview`; with none, `LastSeq` 0,
    `LastMessageAt = CreatedAt`, `LastPreview` empty;
  - `members[].LastReadSeq` per D1;
  - the agent fields per 4.4.
- `takeOver` keeps its `LastSeq == 0` shortcut: after the rebuild, 0 means the conversation has no messages anywhere.

### 4.4 A Tanto turn that was running when the owner changed
Today a stored `agent_state=RUNNING` makes the new owner hold an orphan turn, which the watchdog ends at once with the
"interrupted" SYSTEM message (`instance.go:154`, `agentturn.go:135`). Without the stored state, the newest message
tells the same thing: in a Tanto conversation, if the newest message is a user's TEXT message, its turn never got a
reply. The rebuild then sets `AgentState = RUNNING` and an orphan turn with
`turnId = aicommon.DeterministicID("orphan|" + newest.MessageId)`, so the SYSTEM message has a deterministic ID
(`AgentReplyMessageID(turnId)`) and a second load of the same state does not post a second one. Otherwise a Tanto
conversation gets `AgentState = IDLE`, as `newConversationMembers` sets it. A reply that the agent sends after that
is rejected as today (`messagewrite.go:128`).

### 4.5 Messages must be in chat-orm before another owner reads them
Today the release PUT carries `last_seq`, so the new owner never depends on the message writes. Now it does: messages
are sent with `Multicast` and are not awaited (`writebehind.go:76`), so the new owner could read the area before the
last messages arrive and give a new message a `seq` that is already used.
- **Release (rebalance):** after the existing flush wait, and before the release PUT, the old owner checks each
  released conversation with one read of its own area: the newest stored `seq` must equal its `header.LastSeq`. A
  conversation that does not match after a short retry (3 reads, one flush interval apart) is owned again and not
  released, as the code does today when chat-orm refuses the PUT.
- **Graceful shutdown (`drain`):** after the aggregators shut down, the same check for the conversations that got a
  message in the last two flush intervals (the write-behind records them), bounded by a total of 10 s, logging the
  ones that did not match.
- **Crash:** the messages of the last flush interval are lost, as today. The rebuilt `last_seq` is then the newest
  stored message, so numbering continues without a gap. Today it continues after a gap or reuses numbers, depending on
  which write reached chat-orm.

### 4.6 ORM callback
`validateChatConversation` no longer zeroes `NotifSeq` (`ChatCnvDbServiceCallback.go:37-38`); the decorator does it.

## 5. Decisions (taken 2026-12-04)
- **D1. Read positions after a load.** Nothing in the database holds them any more. (a) Every member has read up to the
  rebuilt `last_seq`: after a restart or a move, unread badges of that conversation are cleared. (b) Every member has
  read nothing: every message of that conversation shows as unread. (c) Keep `last_read_seq` persisted, written only
  with the PUTs that stay (create, members change, release), which loses positions between those PUTs.
  **Recommended: (a).** Today a crash already loses up to 5 minutes of them.
- **D2. An area with no chat-orm replica at all** (scaled down, limit 6 of the replicas plan): skip it, so the
  conversation loads. If its newest messages were there, `seq` numbers are reused. Recommended: skip and log it. The
  alternative is that the conversation can't be loaded until the replica is back.
- **D3. Out of scope, for a separate change if you want it:** the load tool opens a new conversation per script
  (`-new-conv-per-script`, ~67 new conversations/s at 7.5K), and its `prepare` sends POST then PATCH for the profile,
  which `createConversation` already accepts in the POST.

## 6. Limits and risks
- **Load cost.** Every load reads one message per area (3 areas today) on top of the window read. A restart of a pod
  that owns 30K conversations (the 7.5K run) adds ~90K small reads to its reclaim. They run in parallel per
  conversation, with the same bounded workers as assignment (8).
- **First real run of the ORM's operational path with Postgres.** l8orm `TestOperationalOrmService` has not run
  (`/var/loader.so` has no admin credential, decorators handoff section 4). The KIND run in Phase 6 is its first run
  against a real database.
- **Conversation writes that stay.** In the 7.5K test, about one PUT per new conversation (the tool's profile PATCH
  usually lands in the same flush and is coalesced). That is ~67/s. Whether chat-orm keeps up with that is measured
  only by the scale run (Phase 7).
- **Moved conversations still show no older history** (limit 13). This plan reads other areas only for their newest
  message.

## 7. Duplication audit (PlanRequirements)
| Code | Copies | Behavioral lines | Decision |
|---|---|---|---|
| Walking the health records for a service (`Participants`, new `MessageAreas`) | 2 | ~6 | One helper that returns a node's areas of a service; `Participants` and `MessageAreas` use it |
| GET to one `ChatMsgDb` area (`readMessages`, new `newestMessage`) | 2 | 2 | `newestMessage` calls `readMessages` with an area argument; `readMessages(query)` keeps its signature through a one-line wrapper |
| "Newest message → header fields" | 1 | — | One function, `rebuildHeader`, used by every load path |

No pattern reaches the extraction limit, so there is no Phase 0.

## 8. Phases

### Phase 1: model (l8ai)
1. `proto/l8ai.proto` per 4.1; `make-bindings.sh`: the `l8reflect` import `sed` also for `./types/l8ai`.
2. Run `make-bindings.sh` (Docker and the protoc image); check that `go/types/l8ai/l8ai.pb.go` imports
   `github.com/saichler/l8types/go/types/l8reflect`.

### Phase 2: vendoring
l8ai `go/vendor.sh` (its last lines are `go mod tidy` and `go mod vendor`, no git), so l8ai's vendor gets l8types
`e761e37`, l8reflect `9d8997b` and l8orm `9e28142`.

### Phase 3: write path (l8ai `chat`, `orm`)
`publishHeader` kinds and every call site (4.2); `MembersFlushInterval`, `pending` and the 5-minute PUT removed from
`writebehind.go`, `common/defaults.go` and `ChatConfig`; the callback change (4.6).

### Phase 4: load path (l8ai `chat`, `common`)
`MessageAreas` and the shared health walk; `newestMessage`; `rebuildHeader` with D1, D2 and 4.4, called from
`takeOwnership` for loaded conversations.

### Phase 5: release and drain (l8ai `chat`)
The stored-`seq` check of 4.5 in `release` and `drain`; the write-behind records the conversations with recent
messages.

### Phase 6: build, tests, KIND
1. l8ai: `go build ./...`, `go vet ./...`. Unit tests in `go/tests` for `rebuildHeader` (no messages, newest in
   another area, orphan turn, D1), for the `publishHeader` kinds (a message queues no header write, a title change
   does), and for the release check. The ORM tests need a chat Postgres; they run on KIND.
2. After the l8ai push: probler takes the new l8ai (its vendor script), all probler images rebuilt.
3. KIND (probler):
   - chat e2e, desktop and mobile (`28-chat`, `29-chat-profiles-and-panels`, `mobile/07-chat`): conversation list
     preview and order, unread badges, Tanto answers;
   - stack suite (`npm run test:stack`): restart, crash, loss, rebalance. After each event: the conversation's
     messages continue with the next `seq`, no `seq` is used twice, preview and order are right, read positions per
     D1, a turn interrupted by a crash shows the SYSTEM message once;
   - chat-orm database: `last_seq`, `last_message_at`, `last_preview`, `agent_state`, `agent_turn_id`, `notif_seq`,
     `expected_summary_up_to_seq` and `last_read_seq` are empty in every row after a run;
   - the full e2e suite, for regressions.

### Phase 7: 7.5K scale run (only when you ask)
`STAGES=7500 ./run-scale-test.sh stages` on a fresh cluster, compared with `s7500-20261202`: stage result, p99, and
the conversation backlog when the load stops (the drain log's conversation count against the number created).

## 9. Traceability
| # | Section | Gap / Action Item | Platform | Phase |
|---|---|---|---|---|
| 1 | proto | 8 fields operational (4.1) | Backend | 1 |
| 2 | proto | `make-bindings.sh` import rewrite for `types/l8ai` | Backend | 1 |
| 3 | vendor | l8ai gets the operational support | Backend | 2 |
| 4 | chat | per-message and per-turn header changes are not written (4.2) | Backend | 3 |
| 5 | chat | read-position changes are not written; 5-minute PUT removed | Backend | 3 |
| 6 | chat-orm | `NotifSeq` zeroing replaced by the decorator (4.6) | Backend | 3 |
| 7 | chat | `last_seq`, `last_message_at`, `last_preview` rebuilt from the newest message over all areas (4.3) | Backend | 4 |
| 8 | chat | read positions on load (D1) | Desktop + mobile | 4 |
| 9 | chat | missing area (D2) | Backend | 4 |
| 10 | chat | interrupted Tanto turn found from the newest message (4.4) | Desktop + mobile | 4 |
| 11 | chat | release checks that the messages are stored (4.5) | Backend | 5 |
| 12 | chat | drain checks that the messages are stored (4.5) | Backend | 5 |
| 13 | l8ui chat | preview, order, unread, Tanto state after restart, crash and rebalance | Desktop + mobile | 6 |
| 14 | chat-orm | operational columns stay empty | Backend | 6 |
| 15 | all chat users | no regressions | Desktop + mobile | 6 |
| 16 | chat-orm | conversation backlog at 7.5K | Backend | 7, when asked |
| 17 | load tool | new conversation per script, POST + PATCH in `prepare` (D3) | Backend | not in this plan |

## 10. Rule check
| Rule | How this plan follows it |
|---|---|
| PlanRequirements | Written to `plans/` and approved; duplication audit (7), platforms in the matrix, traceability (9), final verification on KIND (Phase 6) |
| Backward compatibility | No field number or type changes. Rows written before this change keep stale values in the operational columns; they are never read, because the load rebuilds every operational field |
| FrameworkInterfaceBoundaries | No framework change: l8types, l8reflect and l8orm already have the decorator. Only l8ai changes |
| Operational decorator decisions | ORM only (decision 8); the chat pod's restart behavior is its own design choice (decision 7): it rebuilds the fields |
| Vendoring and git (decorators handoff section 3) | Vendoring only through each repo's `vendor.sh`; no `go.mod` or `go.sum` is committed; commits and pushes are part of this approved plan |
| Infrastructure bugs | None found while reading. The l8orm Postgres tests that never ran are a known blocker (risk 6) |
