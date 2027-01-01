## v0.3.49

- WorkBuddy priority persistence reads the current canonical physical credential before deciding whether to save, then verifies the physical integer after a single bounded save. Stale listed priorities and callback-only success no longer count as physical verification. Malformed documents, identity changes, detected conflicts and unreadable or unequal readbacks are reported with sanitized cycle summaries.
- File-backed regressions separate listed metadata, callback cache and physical JSON, covering stale skips, no-op verification, failed saves, refreshed-field preservation and later overwrites. Ranking, default opt-outs, provider requests and ordinary pacing remain unchanged. Verification establishes equality at the readback instant; concurrent whole-document writers can still race with a save or change priority later.

## v0.3.48

- Equal-expiry WorkBuddy package rows follow the same prefer-used and package-name policy as account ranking. A deterministic per-row balance tie-break keeps selected rows independent of provider row order. Direct picks, next-pick display, and priority writes share this selection, with explicit prefer_used false preserved.
- Add same-name and mixed-package row-permutation regressions through the meter parser, console, and persisted priorities. Existing expiry, stale/error, credential-list max_age fallback, display sums, and paced meter behavior remain unchanged.

## v0.3.47

- WorkBuddy Global expiry-first includes Bonus Pack by default. Accounts are ranked by their earliest positive, unexpired package row across Bonus Pack, Free Plan Subscription, and Check-in Bonus Credits. Expiry takes precedence over prefer-used and package-type preferences; those break equal-expiry ties. Direct picks, displayed next pick, and fill-first priority integers use the same ranking.
- Bonus Pack is a ranking package on the console. Exhausted, expired, missing-expiry, stale, and failed observations remain ineligible; another positive package on the account can still qualify. Existing opt-out and serial 600ms usage-fetch pacing remain available.

## v0.3.46

- WorkBuddy Global usage fetch is same-vendor serial with a 600ms gap, matching FreeTier 2API `batchAccountGap` / `runGroupedBatch`, so a six-account cycle does not burst into WorkBuddy WAF HTTP 429. Other providers keep `maxConcurrentProbes = 4`. A 429 stays a transient fetch error: the catalog row is kept, last success overlays as stale, and this cycle does not retry the billing POST.

## v0.3.45

- WorkBuddy Global console keeps every currently listed host auth and shows last successful usage as **stale**, or an **error** stub, when this cycle's usage fetch fails. Picks and fill-first priority writes stay fail-closed on this-cycle successes only. A failed credential listing no longer wipes the last catalog.

## v0.3.44

- WorkBuddy Remaining display source selection matches `packageRemainUsed` only when the selected pair is complete. Explicit `CycleCapacitySize > 0` requires explicit `CycleCapacityRemain`; missing or null remain is **Not supplied** even if Capacity exists. `CycleCapacitySize` missing or `<= 0` uses the explicit Capacity pair. Display numbers reuse `packageRemainUsed` after that presence check, including `CycleCapacityUsed` (size 100 remain 90 used 40 displays 60/100). Cycle `0/0` plus Capacity `79/100` displays 79/100; ranking Remain/Total stay 79/100. Ranking `packageRemainUsed` still treats missing cycle remain/size as 0 via `int64OrZero`; picks, fill-first 100/99/98, and `PatchPriority` are unchanged. Bonus Pack stays display-only. Mixed complete/incomplete same-name SUM stays **Not supplied**; complete 5/25+40/400 still 45/425.

## v0.3.43

- WorkBuddy Global Remaining bars SUM same-name display remain/total inside one observation, matching FreeTier OAuth 资源包明细. A row is display-present only when both CycleCapacity remain/size are explicit JSON numbers, otherwise both Capacity remain/size. Duplicate complete Check-in rows 5/25 and 40/400 display 45/425; Bonus Pack rows 30/30 and 420/450 display 450/480. An incomplete same-name row, or a Bonus Pack with only `CapacitySize` / null remain, is **Not supplied** rather than 0/size. Ranking `packageRemainUsed` still treats missing cycle remain/size as 0; picks, fill-first 100/99/98, and `PatchPriority` stay per-row Cycle Remain>0 with future expiry. Bonus Pack stays display-only. Identical complete package lists still show identical Remaining; the live identical-across-accounts fingerprint remains possible.

## v0.3.42

- WorkBuddy Global Remaining bars are that account's OAuth 资源包明细 Capacity remain/size. Each observation keeps its own `Packages` copy from that credential's meter `Accounts[]`. Duplicate same-name display rows still keep the largest CapacitySize **within that observation only**. Matching Capacity across accounts is displayed when that observation supplied it. Missing or null Capacity remain/size is **Not supplied**. Remaining is never filled from CycleCapacity ranking remain.
- WorkBuddy meter UID is read only on the WorkBuddy list/probe path (including nested `auth.uid`). Global `parseAuthMaterial` UserID/UID match v0.3.41, so xAI `ProbeRequest.UserID` ignores nested `auth.uid`.
- Compact WorkBuddy Global card: remain/size primary, % secondary, Bonus Pack display-only chip, missing vs verified 0, amber only for ranked FPS/Check-in ≤15%. Narrow/mobile stacks account cards and Remaining labels so remain/size does not clip. Desktop rows are tighter. Ranking, picks, fill-first 100/99/98, and `PatchPriority` stay on v0.3.40 `packageRemainUsed` CycleCapacity.

## v0.3.41

- WorkBuddy Global Remaining bars use OAuth 资源包明细 **Capacity remain/size** when `CapacitySize > 0`. CycleCapacity (25/30) is never shown as Remaining. Duplicate same-name display rows keep the largest CapacitySize, then the largest remain (Check-in 55/425 over 0/25). Ranking, picks, and fill-first 100/99/98 stay on v0.3.40 `packageRemainUsed` Remain/Total (CycleCapacity when `CycleCapacitySize > 0`).
- Missing packages are JSON `present: false` with UI **Not supplied**. Capacity display is present only when both `CapacitySize` and `CapacityRemain` are explicit numbers; omitted or JSON null remain/size is never 0/100. Explicit `CapacityRemain: 0` with `CapacitySize: 100` is verified empty. Bonus Pack is `display_only: true` with a display-only chip and a slate/muted bar. Warn/amber is only for ranked Free Plan Subscription or Check-in Bonus Credits at ≤15% left.
- Console copy stays on the existing WorkBuddy table: remain / size primary, % secondary (`79 / 100 · 79% left`). Narrow view uses stacked account cards so remain/size does not clip. Ranking, next-pick, and fill-first integers stay on Free Plan Subscription and Check-in Bonus Credits only.

## v0.3.40

- WorkBuddy Global Remaining shows three stacked bars in this order: **Free Plan Subscription**, **Check-in Bonus Credits**, then **Bonus Pack** (display only). Each bar is a short label, `N% left`, and the existing usage bar (warn at ≤25%; empty/muted at 0 remain or when the package is absent). Ranking, next-pick, and fill-first integers stay on Free Plan Subscription and Check-in Bonus Credits only; a huge Bonus Pack remaining does not change eligibility or 100/99/98.
- `/data` keeps the ranking package on `remain` / `remaining_percent` and adds a `packages` array of `{name, remain, total, remaining_percent, expires_at}` for the three bars. A missing package is emitted at 0% left with no invented total. The Package column remains the ranking package.

## v0.3.39

- WorkBuddy Global ranking is applied fill-first, matching Codex text fill-first. Eligible accounts lead; with `prefer_used` (default true) used remaining packages (`remain < total`) lead unused (`remain == total`); **Free Plan Subscription** leads **Check-in Bonus Credits**; then earliest remaining expiry, host priority descending, and stable auth ID. Picks follow this same order so next-pick is prio 100.
- When `workbuddy_global_expiry_first` is on and `write_priorities` is true (default), each WorkBuddy probe writes fill-first integers onto WorkBuddy Global credentials only (`#1` = 100, then 99, 98; exhausted = 0) through `host.Client.PatchPriority`. Unchanged values are skipped. WorkBuddy CN, Codex, other providers, shared quota, pins, and Live order are not written on this path. `write_priorities: false` still displays the integers.
- The WorkBuddy Global card first column matches Codex (`#N` plus muted `prio 100` via `fill_first` / `fill_first_order`). Next-pick copy is applied fill-first / usage queue. The footer states that `write_priorities` applies 100, 99, 98 to WorkBuddy Global credentials.

## v0.3.38

- Plugin status page adds a separate **WorkBuddy Global** card below Codex Accounts, matching the Muse layout: expiry-first badge, in-memory snapshot chip, next-pick / eligible / package / setting tiles, and a table of eligible plus exhausted accounts ranked by earliest future expiry of remaining Free Plan Subscription or Check-in Bonus Credits.
- The card reads a console-facing WorkBuddy observation list from the same in-memory snapshot family as picks. Exhausted (zero-remaining) accounts appear on the page; pick eligibility stays fail-closed and still omits those IDs. Codex `combined_accounts` is unchanged. Setting `workbuddy_global_expiry_first: false` hides the card without extra probing.
- `/data` includes `workbuddy_global` JSON matching the page. Credential IDs on the card are redacted like other status-page filenames. The page still makes no WorkBuddy priority writes.

## v0.3.37

- Default `workbuddy_global_expiry_first` is now `true` (registered Plugins field: Default true). Empty YAML and `enabled: true` with the key omitted enable single-provider freetier / workbuddyglobal expiry-first picks. Set `workbuddy_global_expiry_first: false` to leave that queue with FreeTier 2API. Routing contract otherwise unchanged: no WorkBuddy priority writes; Codex, Live Voice, `fill_first_pins`, `prefer_used`, and `write_priorities` stay as they were.

## v0.3.36

- Add opt-in `workbuddy_global_expiry_first` (default `false`, registered as a boolean Plugins field). When enabled, single-provider requests on `freetier` or canonical `workbuddyglobal` routes pick from host-supplied candidates by earliest future expiry of positive-remaining `Free Plan Subscription` or `Check-in Bonus Credits` packages (case-insensitive trimmed exact names; `Bonus Pack` ignored), then host priority descending and stable auth ID. `write_priorities`, `prefer_used`, `fill_first_pins`, Codex, Live Voice, and other providers are unchanged.
- Discovery requires a WorkBuddy Global `vendor` in credential JSON and rejects conflicting provider, realm, or domain fields. Probes use the WorkBuddy Global personal meter, with a 404-only `/v2` fallback.
- Fail closed on stale (`max_age`), zero/missing/past-expiry credits, errors, malformed bodies (empty `{}`, missing/null `Response.Data.Accounts`), and pages of 100+ entries. Successful empty `Accounts: []` is a valid noneligible observation; HTTP/parse failures remove prior eligibility immediately rather than retaining it.
- WorkBuddy observations stay in a separate in-memory snapshot; the feature does not write WorkBuddy credential priorities or shared quota. Opt-out disables picks immediately and discards in-flight results.

## v0.3.35

- Separate auto Live Voice order from text priorities when no explicit Live allowlist is configured. Initialize a durable hashed-identity-only order before any Codex priority write, keep the sequence stable across text writes and plugin reload, and append new credentials. Explicit allowlists and existing Live eligibility, failover and limit rules remain authoritative.
- Hold Codex priority writes if the independent Live baseline cannot be durably prepared. The console identifies a pending baseline and distinguishes Text ranking from the actual independent Live order. No change to the Linux/Windows-only release matrix. The previous v0.3.34 rollout was rolled back because its empty-allowlist fallback used the very host priority updated by Text.

## v0.3.34

- Release binaries now cover Linux amd64, Linux arm64 and Windows amd64. macOS binaries (Intel/Apple Silicon) are intentionally not distributed by this CI release workflow; macOS remains source-build-only.
- Ships the v0.3.33 Codex weekly-unused-before-pin fix. No routing-source changes from that revision. v0.3.33 was tagged but its Apple Silicon runner was unavailable and the release job did not publish; the original tag remains unchanged.

## v0.3.33

- Codex text: a fresh, eligible weekly reading at exactly 0% used temporarily leads saved pins. With two unused accounts, the existing tie order applies; each rejoins the usual order on its first observed usage. Pins are retained and take the lead again when none remain unused.
- A short-only, monthly, stale, expired or exhausted reading does not qualify for this exception. Fractional weekly usage is not rounded back to “unused”. Disabling `prefer_unused_codex` keeps pin precedence. Live Voice order is unchanged.

## v0.3.32

- Text fill-first is the first column. Default sort is text fill-first; opt in to Live order. Empty quota cells say Waiting for probe. Browser refresh does not probe.

## v0.3.31

- Combined Accounts lists rows in text fill-first order by default. Live order stays the configured voice allowlist in its own column.

## v0.3.30

- Pin and Probe reuse the same-origin CPAMC login (`cli-proxy-auth` in localStorage). No extra management-key field when already logged in.

## v0.3.29

- Persist operator fill-first pins to JSON so they survive rearrange and restart. Default file is next to live_state_file, else expiring-first-fill-first-pins.json in the process working directory.

## v0.3.28

- Stop cropping Pin to "Pi n". Filenames wrap two lines. Details tables stack as labelled rows under 720px instead of letter-stacked headers.

## v0.3.27

- Put the management key on the Accounts card so Pin works with Details collapsed. Pin/probe read the field on click, including password-manager fills.

## v0.3.26

- Mobile account cards no longer abort when weekly/five-hour windows are empty.

## v0.3.25

- Mobile combined list uses stacked account cards. Other Details tables keep a horizontal scroll instead of letter-stacked headers. Live Voice docs fold under a summary.

## v0.3.24

- Headers: Last used Live, Text fill-first #1, Next Live. Columns: Live order and Text fill-first #. Show text priority 0 as an explicit rank. Text-only Codex accounts stay visible. Duplicate Team/Plus labels get a privacy-safe suffix. Weekly/five-hour bars stay labelled as text quota.

## v0.3.23

- Combined table shows Live # and Fill-first # side by side. Extra Codex accounts not on the Live allowlist are marked not Live.

## v0.3.22

- Exclude FreeTier / WorkBuddy from Expiring First Picks, probes, fill-first integer writes, and schedule/preview rows. Host + FreeTier 2API keep that queue.

## v0.3.21

- Combined Account column shows the credential filename with flex ellipsis (full name on hover) and the plan label underneath, matching Quota Management.

## v0.3.20

- Combined-row labels use host plan_type when the credential filename is redacted (Free / Plus / Team / Pro instead of Account).
- Fold Probe controls into Details. Plan chips include Free (and other observed plan types).

## v0.3.19

- Compact Accounts console: Live order, selected, first fill-first, and weekly/five-hour bars on one Codex list. Fold probe, sticky pins, audit, and per-model reprints. Add `?embed=1` and `/embed`.
- `fill_first_pins` pin Team/Plus plans or exact credentials to fill-first 100, 99, … without changing `live_auth_ids`. Pinned exhausted accounts keep their integer.

## v0.3.18

- Schedule outcome weekly and five-hour cells use the same usage bar as Other quota readings (`% used / % left` plus remaining bar and reset).
- A probed provider still gets a fill-first priority table after restart even without `preview_models` or a pin, so Codex websocket pools keep the account-priority table.

## v0.3.17

- Rank unused Codex weekly windows (0% used) first (`prefer_unused_codex`, default true) and write those integers into credential priority, so real traffic starts the OpenAI weekly timer instead of leaving 100% / 6d accounts at the back of the queue.
- If an unused Codex weekly window is still at 0% after `codex_window_start_after` (default 30m) plus a random `codex_window_start_jitter` (default 10m), send one tiny Codex responses request (default model `gpt-6-luna`, short human-like prompt pool, Codex CLI User-Agent, one account per probe cycle). Disable with `codex_window_start_ping: false`.

## v0.3.16

- Retract remembered Live usage limits when `host.auth.list` still includes the credential without `usage_limit_reached` and the remember is longer than 1h. Access-log `POST /v1/realtime/calls` 429s without `resets_at` are remembered for **1h**, matching the StatusMessage fallback, instead of a 7-day weekly guess that stayed stale after Live minutes reset.

## v0.3.15

- Default Live Voice to **all available Codex OAuth** credentials when `live_auth_ids` / `live_oauth_ids` is empty, in host fill-first order. API keys are skipped. If none are present or eligible, Live stays with the host scheduler. An explicit list still wins, including `fail_closed`. `live_oauth_ids` is accepted as an alias of `live_auth_ids`.

## v0.3.14

- Probe FreeTier WorkBuddy (`workbuddyglobal`, `workbuddycn`) credit packages in-process and rank them on Expiring First. Remaining/total credits map to used percent; empty packs such as `0 / 440` count as exhausted (priority 0).
- `prefer_used` (default true) ranks WorkBuddy accounts that already have usage ahead of unused 0% used accounts, then still uses soonest package expiry inside each group. Set `prefer_used: false` for expiry-only order.

## v0.3.13

- Show a bounded **Recent Live decisions** audit on the Live Voice page (last 32 picks, rejects, and skips, with credential IDs). Persist it in `live_state_file`. This is the table from the old `cpa-live-voice` page, now on the scheduler that is actually loaded.

## v0.3.12

- Persist **in use** / **last used** and remembered Live `usage_limit_reached` deadlines across reloads (`live_state_file`). Keep those deadlines after the host listing drops StatusMessage. Scan `live_access_log` for a later `POST /v1/realtime/calls` 429 and skip that account until the weekly Live window. Show last skips on the status page.

## v0.3.11

- Skip Live `usage_limit_reached` and host-cooling `live_auth_ids` credentials, then pick the next allowlisted account. Mark **in use** (last successful Live pick within two minutes) and **last used** on the status page. Log the Live pick and each sanitized skip. Do not clear Live-pool cooldowns from Codex text quota probes.

## v0.3.10

- Separate Live next pick (`live_auth_ids` among host-enabled credentials) from CPA host fill-first (account priority) on the status page. Priority 0 from weekly-text ranking is no longer shown as a green Eligible next pick.

## v0.3.9

- Show Live Voice pool usage and fill-first scheduling on the status page: `live_auth_ids` order, host eligibility, next/last pick, and pick/reject counts. Weekly-soonest Schedule outcome stays text quota and is no longer labelled as the Live account list.

## v0.3.8

- Live Voice fill-first follows the configured `live_auth_ids` order. Host credential priority, including weekly-soonest integers from `write_priorities`, no longer chooses which allowlisted Live account is tried first.

## v0.3.7

- Name credentials by CPA's own credential ID in the console page and every JSON route, the same ID the management API uses, instead of the hashed `antigravity-…`/`acct-…` labels. Rename credentials if a name should stay private: the status page and its `/data` route are public.

## v0.3.6

- List every changeable plugin setting on the CPA Plugins form with the ParseConfig default in the field description: `max_age=30m`, `probe_interval=5m`, `switch_after=5m`, `reserve_percent=0`, `clear_stale_cooldowns=true`, `write_priorities=true`, `probe_antigravity_claude_gpt=false`, `fail_closed=true`.

## v0.3.5

- Show Codex weekly-soonest **Order** on the schedule table and write those integers into credential priority. Websocket Codex requests still go to the host, which fill-firsts using 100/99/…. Five-hour exhausted Codex accounts stay Priority 0.

## v0.3.4

- After each probe, write weekly-soonest **Order** into credential **priority** integers (`#1` = 100, then 99, 98…; exhausted = 0). Larger value means higher CPA fill-first priority. Failed probes keep the current integer. Disable with `write_priorities: false`.

## v0.3.3

- Combine ranking and quota into one **Schedule outcome** table: order, next/last pick, saved account priority, Gemini weekly and five-hour remaining.
- Skip Antigravity Claude/GPT/OpenAI probes and windows by default (`probe_antigravity_claude_gpt`, default false).
- Reload the live host account list and priorities on every display refresh. Quota numbers still follow `probe_interval` or Probe now.

## v0.3.2

- Show **Account selection order** above quota details for configured and observed models. Include ranked accounts, predicted next pick, last selected account, ranking reset, five-hour eligibility, saved account priority, and exclusion reasons.
- Reuse the request scheduler's quota eligibility and reset comparison logic for the displayed order. Preserve excluded runtime accounts in the read-only listing so disabled, unavailable, cooling down, stale, exhausted, and missing-reading states remain visible.
- Use one ranking snapshot for the winner preview and ordered table. Keep account priorities and routing state unchanged when rendering.
- Add regressions for display/pick consistency, five-hour reset return, priority ties, websocket delegation, private labels, and read-only rendering.

## v0.3.1

- Replace example model previews with configured `preview_models` and routes observed in scheduler picks. Preview the daily Antigravity route with `provider: antigravity`, `model: gemini-3.8-flash-high`.
- Use distinct stable hashed account labels across quota, pins and previews; retain full IDs only in private host state and existing logs.
- Add 30-second cached display refresh, Refresh display, and a management-key-protected Probe now action. Keep the key in page memory. Contain wide tables on mobile.
- Separate registration from observed scheduler decisions and count successful quota readings accurately. Apply runtime disabled/unavailable/cooldown eligibility and preserve Codex websocket delegation in previews.
- Correct Antigravity quota request identity, project resolution, endpoint fallback and deterministic window parsing. Report safe provider failure statuses.
- Retain last successful quota evidence with its original age during failed probes, expire it through `max_age`, and remove disabled/deleted credentials from probe snapshots.
- Add deterministic five-hour exhaustion/reset and weekly rollover regressions. Use configured `max_age` for quota-file overlays.

## v0.3.0 (karlorz fork v1)

- **In-process quota probes.** The plugin now reads Antigravity, Claude, Codex and xAI quota itself, on a background `probe_interval` (default `5m`), through the host's HTTP transport. Picks read the in-memory snapshot and never call a provider. Antigravity is probed once per model group (`gemini` and `claude_gpt`); Claude, Codex and xAI have a single metered pool each.
- **Quota file is now optional.** A file reading younger than `max_age` still wins over the probe reading for the same account; an empty or missing file leaves the probe readings in use.
- **Live Voice passthrough.** Codex Live/Realtime traffic is decided by a `live_auth_ids` allowlist, ahead of the weekly-soonest ranking, with `fill-first` and optional `fail_closed`. With no allowlist, Live requests are left to the host's built-in scheduler. This replaces running `cpa-live-voice` alongside this plugin: give `expiring-first` priority `110` and `cpa-live-voice` priority `100`, and this plugin serves both paths.
- **Console page** at `/v0/resource/plugins/expiring-first/status`: pins, per-account windows (provider, redacted auth, 5-hour and weekly remaining/reset, Antigravity model group, probe age and error), the next pick per provider, and the picks this plugin served. Management routes `GET .../quota` and `POST .../refresh`.
- Credential IDs are redacted on the page and in the JSON routes.
- Requires CLIProxyAPI 8.0.12 or newer.

## v0.2.0

- **Clears stale cooldowns.** When a quota reading taken after an account's quota cooldown began shows quota left (for example after a limit reset was spent), the plugin clears the cooldown through `host.routing.reset_cooldown`, so the account is usable at once instead of at the original reset time. Only cooldowns longer than 30 minutes are considered; checked at most once a minute. Needs CLIProxyAPI 8.0.12 or newer; on older hosts the call fails with a logged warning. Turn off with `clear_stale_cooldowns: false`.

## v0.1.0

First release. Routes each provider and model pool to the available account whose longest usage window resets soonest and still has quota, read from a quota file (schema `expiring-first.quota.v1`). Falls back to sticky fill-first routing without fresh readings. Based on [sticky-fill-first](https://github.com/magoz/cpa-sticky-fill-first) v0.4.0: pins, `pins_file` and the pins route work the same way.

Requires CLIProxyAPI 7.3.8 or newer.
