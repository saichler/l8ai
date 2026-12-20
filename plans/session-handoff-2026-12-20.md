# Session handoff: 2026-12-20, the "blank Edit form" on the Alarms screens

Previous session: `claude --resume 93c22d14-3b83-4257-b4ac-4dec654b268a`

## The issue

`probler/e2e/tests/desktop/22-crud-all-models.spec.ts` failed once and passed on
retry in all three full e2e runs on kind:

> the Edit form opened completely blank for an existing record -- saving it would wipe the record

| Run | Screens |
|---|---|
| 1 | NotificationPolicy, EscalationPolicy |
| 2 | EscalationPolicy |
| 3 | AlarmDefinition |

## What we know: in run 3 it was the test, not the form

The trace of run 3 shows the test read the popup while it still said "Loading...".

How Edit works (`l8ui/shared/layer8d-forms-modal.js`, `openEditForm`):
1. It shows a popup with only "Loading..." in it (no inputs).
2. It fetches the record.
3. It closes that popup and shows a second one with the filled form.

How the test checks it (`probler/e2e/drivers/crud.ts:159`, `assertEditPrefill`):
it clicks Edit, calls `popup.waitForOpen()` (`pages/Popup.ts:37`), then reads the
inputs once. `waitForOpen` only waits for *a* popup, so the Loading one satisfies it.
No inputs means 0 filled fields, which is reported as "completely blank".

Times from the trace (14:46, 2026-12-19, UTC):

| Time | What |
|---|---|
| 43.768-43.798 | the test clicks Edit |
| 43.796 | the record fetch starts (307 redirect, see below) |
| 43.800-43.805 | `waitForOpen` is satisfied |
| 43.807-43.815 | the test finds the popup body to read its inputs |
| 43.809 | the redirected fetch starts; it takes about 2 ms, before the form can render |
| 43.823 | the test clicks the popup's close button |

The server's answer was 200 with the full record (name, description, eventPattern, ...).

Not proven:
- Runs 1 and 2 have the same error text, but their traces were overwritten. The
  same cause is likely, not confirmed.
- That no real blank form exists. See the next section.

## A possible real risk nearby (read in the code, not reproduced)

- `openEditForm` renders `record || {}`. `fetchRecord` (`layer8d-forms-data.js:298`)
  returns `null` when the server answers 200 with an empty list. The Edit form
  then really opens blank, with Save enabled, and Save sends a PUT. This could
  happen if the record was deleted meanwhile or is not visible yet.
- The test closes the Loading popup while the fetch is running. `openEditForm` then
  still calls `Layer8DPopup.close()` (which closes whatever popup is on top) and
  opens the form. So a user who closes "Loading..." may see the form pop up anyway,
  or lose another popup. Not checked.

## Suggested next steps

1. Fix the test: in `assertEditPrefill`, wait for the form itself (a named input in
   the popup body) before reading the values, with a timeout that still reports a
   form that never fills. Check the other users of `waitForOpen` that read an Edit
   form right after it.
2. Confirm: `cd probler/e2e && npx playwright test 22-crud-all-models -g alarms --repeat-each=10 --retries=0`.
   Run it before the change too, for a baseline. If "completely blank" still
   appears after the change, there is a real bug.
3. Propose a guard in `openEditForm` for a missing record: show "record not found"
   instead of an empty form. This is l8ui code, shared by all the apps: show the
   full function to the user and wait for a yes.

## Also seen, not investigated

- `05-dashboard.spec.ts:52` (clicking the k8s card) needed a retry in runs 1 and 2,
  not in run 3. Run 2's error: `Container not found: network-devices-table`,
  logged by `l8ui/edit_table/layer8d-table-core.js:84`. The container is in
  `sections/network.html:86` and the table is created in `js/network-devices-init.js:67`.
- Many UI requests go to `/probler//10/...` (double slash) and cost a 307 redirect.
- The stack suite (`npm run test:stack`, about 2 hours) was not run.

## State

- Last full run (PROBLER_LLM=vllm): 336 passed, 1 flaky (this issue), 0 failed.
- The kind cluster `probler` was up with the current images when this was written.
  If it is gone: `probler/k8s/kind-start.sh`.
- A UI change needs `probler/go/prob/newui/build.sh amd64`, then delete the pod
  `probler-webui2-0` on `kind-probler`. A change only in `e2e/` needs no build.
- All three items of the 2026-12-17 handoff are done and pushed:

| Repo | Commit | What |
|---|---|---|
| l8types | a92dddc | the `secret` field option |
| l8reflect | 7102e20 | clone-and-strip helpers |
| l8services | 6302289, 53dbeab | a user's GET has no secrets; tests |
| l8web | 3d84fbc | live pushes have no secrets |
| l8orm | f752887, 41cf7db | secrets stored encrypted; lists of keyed items read back |
| l8secure | 51eb734, 1b624be | API key hash is secret, the raw key is not kept; test |
| l8ui | 0a6312d | a refused user-name lookup no longer ends the session |
| probler | 6b9dc90, 0372d84 | confirm buttons wired before the popup shows; API key spec 4; l8ui bump |

- `/var/loader.so` was deleted on purpose (the framework tests use the shallow
  provider). The l8secure integration tests need it: `l8secure/build-plugin.sh spring`.
- Leave alone in probler, not ours: `e2e/fixtures/chatapi.ts`, `e2e/fixtures/chatstore.ts`,
  `e2e/tests/stack/01-chat-stack.spec.ts`, `e2e/tests/stack/02-token-lifetime.spec.ts`.

## Rules from the user (still in force)

- No change to framework code (l8bus, l8orm, l8web, l8utils, l8types, l8secure,
  l8services, l8srlz, l8reflect, l8ql, l8common, probler vnet main) without an
  explicit yes. Proposals are shown as **full functions**, then wait. We treated l8ui
  the same way.
- Never test new code on the live 3-node cluster (~/admin.conf) without asking.
  Test on the local kind cluster.
- Build with the official scripts and the `latest` tag only; never invent a tag.
- Run the mechanics (vendor, build, commit, push) without asking. Always commit and push.
- Look in the repos for the answer before asking.
- Explain in plain language.
