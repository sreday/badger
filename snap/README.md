# Snap by Badger

Snap is Marek's "don't forget, to win" list at **https://scan.sreday.com/snap**. It doesn't list mail: Claude reads the Primary inbox and Snap shows only the few high-stakes threads that are slipping:

- a sponsor or host who said "we'll think about it" and went quiet,
- a host who said "let's touch base in 6 months" (it comes back on that date),
- a speaker who cancelled but whose talk is still in the event's `talks.csv`,
- a speaker's talk change that never reached the site,
- a sponsor, host or partner waiting on Mark for a decision, contract or price.

Core rule (Marek 2026-11-12): if Marek answers everything promptly, Snap has nothing to do. Resolved threads, threads he's actively handling, ball-in-their-court threads with nothing at stake, logistics and notifications are never shown. Old loose ends are: a sponsor who wanted to buy six months ago and never heard back is exactly what Snap is for.

There are four tabs. **Hot** opens first: at most five threads where someone wrote in the last 7 days, the ball is with Mark and Claude says it needs him, highest stakes first. It's the plate to clear: answer in Gmail, Snooze or Close one, and it leaves Hot (a snoozed or closed one sits in its own tab's Snoozed or Closed list) and the next hot thread moves up. Hot threads beyond the five wait in their own tab, marked "hot". The other three are the relaxed backlog: **Sponsors** (money from companies), **Speakers** and **Events** (hosts, venues, logistics, partners, the team's own planning, and anything that is neither money nor a talk; there is no Other tab since 2026-11-13). Each lists a top block first (up to five from the last 30 days, highest stakes, freshest), then everything else high, medium, low, freshest to oldest. Drag a thread onto another tab to move it: Claude learns from every move (see "Sorting by hand"). The list is on the left. On the right is the picked thread: the loose end, a summary, its recency (last message, who wrote last, who has the ball, follow-up date) and up to three recommended actions. **Copy for Claude** puts an action's prompt on the clipboard, with the thread's subject, id, people and summary, ready to paste into Claude Code. Snap itself never drafts or writes words in Gmail; what it sends is a heart reaction after a fix it made itself (see "Simple fixes") and a draft made to go out by itself, through one gate (see "Drafts and the mail Snap sends by itself").

**Done**, **Dead end** and **Snooze** take a thread off the list. A loose end Claude flagged never expires on its own, even past a year; only Done or Dead end closes it. A new message on the thread brings it back.

Snap lives inside Snout, like Snoop. It has the same binary, deploy and admin password.

## Who does what: Snout reads, Claude thinks, on Marek's subscription

No API key and no bill (Marek 2026-11-11: "these flows live inside my Claude subscription").

**Snout, every 15 minutes (free):**

1. Lists a year of threads through the Gmail API, with Snap's own Google connection (`google.go`: it reads Gmail; what it may also do there since 2026-11-29 is described under "Simple fixes" and "Drafts and the mail Snap sends by itself" below). Only the **Primary** tab (`category:primary`): Promotions, Social, Updates and Forums never reach Snap, nor do chats, spam and drafts. Threads that leave the list (moved out of Primary, deleted, past a year) leave Snap too, unless they're an open loose end.
2. Reads only the headers and snippets of threads that are new or changed since the last read (Gmail's history id). It drops:
   - threads with no reply from a person: newsletters, notifications (`List-Unsubscribe`, `Precedence: bulk`, auto-replies, `noreply@`, Luma, Calendly, bookings...), calendar answers ("Accepted:", "Geweigerd:"...), Luma host copies, other people's emoji reactions, and Mark's own outreach that nobody answered.
3. Sorts what's left into tabs by rules (never shown: only Claude's read is) and queues a thread for Claude once it's **ripe**. Fresh mail from a person (under 7 days old, someone else wrote last) is ripe after **2 minutes**: that is the fast lane behind the Hot tab. Everything else keeps the relaxed rules: someone has waited on Mark **24 hours**, a speaker thread where Mark wrote last has sat **48 hours**, or the thread has been quiet **2 weeks** (a deal gone cold). The excerpt is short: who, when, and only the new text of each message (quoted replies and signatures cut), the first message and the last five.
4. Checks every speaker who cancelled (after 48 hours) against the upcoming events' `talks.csv` in the site repos. Once the talk is off the lineup, the loose end closes by itself.

**The fast lane, every minute (free, `hot.go`):** Snout lists only the last two days of the Primary tab (one Gmail call) and reads the threads that moved. When fresh mail from a person waits in the queue, Snout starts the reading routine itself through its API trigger, at most once every 5 minutes and not while the routine is already reading. Anything else that waits in the queue (a thread that turned ripe, one sent back for another read) starts it too, day or night: at most once every 10 minutes, not within 10 minutes of the routine's last fetch, and the same queue again only after an hour, so a start that fails or a thread a run can't settle is retried without being fired at all day. The schedule is the safety net, twice a day since 2026-12-19: most of its hourly runs found the queue empty. A hot thread reaches the Hot tab with its three options about 3 to 5 minutes after the mail arrives, day or night. This needs the routine's API token once: open the routine, Edit, add an API trigger, generate the token and paste it in Snap's Claude menu (kept in `DATA_DIR/snap/read.json`; `SNAP_READ_TOKEN` also works). Without it, everything waits for the next scheduled run. The page redraws itself every minute and the browser tab's title carries the Hot count.

**The routine budget (`DATA_DIR/snap/budget.json`).** The routine runs on an allowance shared with other daily routines, so Snap counts on disk; a restart doesn't reset anything:

- Snout starts the routine itself at most 60 times a UTC day. After that only the scheduled run reads the queue.
- One thread is handed out at most 3 times in 24 hours as it stands. New mail in it is always read.
- One call's new notes send at most 10 threads back to Claude in 24 hours, the newest first; the rest follow the next day. A call with more than 12 people matches threads by exact address only, not by company.
- When the routine API refuses a start (limit reached, token replaced, an error), Snout waits before the next one: 5 minutes, then 10, 20 and so on, at most 6 hours. Pasting a new token clears the wait.

Nothing is dropped. While a limit holds, the Claude menu shows a red pill ("Routine limit reached today"), and the journal has one line per start, per answer and per refusal, with counts only. The limits are constants at the top of the fast lane in `hot.go` and above `callsTick` in `bridge.go`.

The price: every mail from a person is now read by Claude within minutes, including the ones Mark would have answered within the day anyway.

**Claude, whenever the queue has work, and at 06:20 and 16:20 UTC (the routine "Snap: read the loose ends", Claude Code on Marek's subscription):**

Running often costs little: Claude only reads threads that changed (Gmail's history id moved) and are ripe, a heated thread is re-read once per run however many messages arrived, and a run that finds the queue empty stops after one request.

1. `GET https://scan.sreday.com/snap/api/queue` with the bearer token. That returns up to 25 threads, plus the instructions (they live in `prompt.go`, so changing them ships with Snout, not by editing the routine) and how many remain.
2. Reads them, flags only what's at stake (the instructions are strict: "when in doubt, leave it out"; an unflagged thread's answer is just id, history, category and `loose_end: false`), and `POST`s `/snap/api/answers`: `{"model": ..., "threads": [{id, history, category, loose_end, label, why, summary, waiting_on, follow_up_on, priority, company, event, actions, speaker_cancelled, speaker_cancelled_event}]}`.
3. Repeats until the queue is empty, or 8 rounds. A thread Claude has read is not queued again until it changes, so a quiet inbox costs nothing. An answer for a thread that got new mail in the meantime is dropped, and the thread is queued again.

The Claude menu in the header shows the queue, the last answer and the routine's link (**Run now** is on the routine's page).

Why not the Gmail connector inside the routine? Tested 2026-11-11: the routine's safety check flagged posting mail from the connector to an outside server as exfiltration. Here the routine only gets excerpts from Snap and gives answers back to Snap. That passed the check, and the connector's full-thread reads would also cost far more of the subscription.

## Simple fixes Snap does itself (`fixes.go`)

Since 2026-11-29 Snap is no longer read-only in two narrow ways. When a thread asks for a small change to a lineup, Claude adds a `fixes` list to its answer for that thread and Snap does the work during the same read:

A third kind Snap only prepares (since 2026-12-21): a speaker asks to bring **a second speaker**. Snap checks the ask like a fix (the asker is the speaker or the team, the speaker has one row and is alone on it), changes nothing, and hands it to Snort (`bridge.Lineups.ProposeCoSpeaker`), where it waits as a card on the Speakers tab. The Fixed menu shows it as "prepared in Snort, waiting for your click". After every Gmail read Snap asks where the card stands: done counts as a finished fix and the heart below goes out; set aside means the answer to the asker is Mark's. The new person's email address goes to Snort's card and the sheet, never into Snap's fix log.

A fourth kind works the same way (since 2026-12-23): a speaker asks to present **another talk** and gives the new title and abstract. Snap checks the ask (the asker is the speaker or the team, the speaker has one row, the texts are plain and hold no address or phone number), changes nothing, and hands it to Snort (`bridge.Lineups.ProposeTalk`), where it waits as a "Talk change" card. Mark's click there is his yes; once the card is done the heart goes out as for a fix. A typo or a small correction of the talk they already have stays an edit Snap does itself. In-person events only.

A fifth kind, **move** (since 2026-12-23), belongs to Snort's waitlist: a speaker answers the waitlist email with the one event they would like to speak at instead. Snap touches no sheet: it hands the wish to Snort (`ProposeMove`), which checks that the asker is on its waitlist and prepares a card for that event; the heart goes out once that card is done. The waitlist email itself is the one mail Snap writes in Mark's name for Snort (`DraftMail`): fixed words, left in Drafts for an hour, sent through the outbox's gate.

1. **The sheet.** Snap changes the cell in the brand's lineup sheet (Google Sheets API, Snap's own Google connection). It reads the tab right before writing, finds the row by the speaker's name and reads it back after. Two kinds for now: one field of a speaker's own row (job title, company, talk title, abstract, bio, LinkedIn, Twitter) and a solo speaker taken off an upcoming lineup. Names, photos, co-speakers, slots and anything else stay cards.
2. **The website.** Snap asks Snort to push that tab (`bridge.Lineups`, the Push button's own code and keys). It only does so when the website matched the sheet before the fix, so a fix never ships rows somebody is still typing. Otherwise the fix waits ("push the event in Snort and Snap finishes this") and is looked at again after every Gmail read, for two weeks.
3. **The heart.** Only when every fix of the thread is on the sheet and on the website, and Claude said the fixes were all the mail asked for (`fixes_cover_all`), Snap sends a Gmail heart reaction in the brand's colour (purple SREday, green LLMday, orange PLATFORMday, blue Conf42) to the asker's last message, marks the thread read and closes the card. If the mail asks for more, the fix is done and logged, and the card stays Mark's.

The **Fixed** menu in the header lists everything: what changed (old and new text), where it stands, and why something was not done. **Pause** stops it all; while paused, or while something is missing, Claude is not asked for fixes.

Claude proposes, Snap decides: the asker must be the speaker (their address is on the row, their name is the speaker's, or the address carries the surname) or Mark's team; the event must be one Snort lists; the value must be short plain text with no email or phone number; a cell is written as text, never as a formula.

Setup, once: enable the Google Sheets API on the Cloud project; put the sheet ids in `DATA_DIR/snap/sheets.json` (`{"sreday": "<id>", "llmday": "<id>", "platformday": "<id>", "conf42": "<id>"}`; they are not in the repo) or `SNAP_SHEETS`; then **Reconnect Google** in the Gmail menu and allow the two new things (edit sheets; read, send and label mail).

## Drafts and the mail Snap sends by itself (`jobs.go`, `outbox.go`)

**Every draft is a job on disk.** A draft Claude is asked for (a card's reply, "Draft with Claude", a follow-up Snoop asks for) is written to `jobs.json` before its routine is started: requested, writing, in Gmail, then finished or failed. A click on a thread that already has a live job joins it. One loop looks after all jobs: it starts queued drafts when one of the three slots is free, lists Gmail's drafts once, and gives each new draft to the one job it belongs to. After a restart it carries on from the file and never starts a routine a second time. The wheel reads this ledger: it spins while a job is writing, is free again after five minutes without a draft, and shows only the picked option while the draft sits in Gmail. A click after those five minutes first looks in Gmail for the earlier draft and links it instead of asking for a second one. Every change of a job's state is one journal line (ids only).

**One request, many drafts.** What Marek types into "Draft with Claude" may be about several companies ("an offer for each of last year's sponsors"). Claude then saves one draft per company, each to that company's own people, never one email with everybody in Bcc. The job takes its first draft as before and keeps taking new ones until none came for ten minutes (ninety at most): the Log lists every draft with its own Gmail link and says "more may follow" while it is still looking. Only a draft that is certainly the job's is taken: saved after the request, held by no other job, addressed to somebody outside the team, and not in a thread where Snap itself is drafting. The job finishes when every one of its drafts has left Gmail. A call's follow-up and a card's reply stay one draft.

**House notes.** `DATA_DIR/snap/sales.md`, when it exists, goes out with the requests that write to companies (replies and "Draft with Claude"): Marek's own notes on how offers are made. It lives on the server only and is never committed: this repo is public.

**One gate for automatic sends.** The only mail Snap sends by itself is a draft that was made to go out by itself (the message left to an empty call, after its two-hour wait) and a form's waiting draft sent on Snort's behalf. Both go through one function, which asks in this order:

1. the switch in the **Log** menu (on by default; off keeps every draft a draft, and what was due stays held);
2. the day's cap: three sends of Claude's drafts per UTC day (a form's own waiting drafts have a separate stop at 30);
3. the claim: a Gmail draft belongs to one job only, recorded with the draft's id; a second job holding the same id is refused;
4. the sponsor list: the last good list is kept on disk (`sponsors.json`) and never replaced by a failed or empty read; while a read fails, nothing is sent;
5. the checks that were there before (the wait, the draft unedited and complete, recipients from the call only, not a sponsor's case), now with a look at Gmail and at Snoop at that very moment: any newer mail with those people anywhere in the mailbox, or a call booked with them since, keeps it a draft.

A hold is final: the draft stays in Gmail for Mark. Every send, hold and refusal is one line in `outbox.jsonl`, kept for good: time, the job's, thread's and draft's ids, and the rule that decided. No names, addresses, subjects or text. `outbox.json` holds the switch, the day counts and the claims.

**The mail log: every email that goes out by itself** (`maillog.go`, Marek 2026-12-05: "tie all automated emails to the Snap tool, so it appears in its logs and is debuggable"). Whatever sends it (Snap's outbox, the Deck dump reminder's GitHub job, a form's Apps Script) reports to `POST /snap/api/mail` with `Authorization: Bearer <DATA_DIR/snap/mailkey>` (made on first start; it only writes log lines, so it can sit in GitHub secrets as `SNAP_MAIL_KEY`). Body: `flow`, `source`, `brand`, `event`, `outcome` (sent, test, dry, skipped, failed, or checked = looked, nothing to do), `recipients`, `subject`, `reason`, `note`, `thread` or `gmail_search`, `run` (link to the run), `every` (seconds between runs). Every report but `checked` is one line in `mail.jsonl`, kept for good; addresses are cut out of every field. `mailflows.json` keeps each flow's last report per source: a flow quiet for more than twice its interval shows red as "Silent since" in the Log menu, under which the last 14 days of automated mail (Snap's own outbox sends included) are listed with the outcome, why, an Open in Gmail link and The run. A new flow needs no change here: it shows under its own key (or add a name to `mailFlowNames`).

**What was due, alerts and the mail dashboard** (`maildue.go`, `maildash.go`, Marek 2026-12-06: "make it as efficient and as resilient as possible"). The log alone can't tell "nothing to do" from "never ran". So Snap works out what had to go out from the events it reads: every event's day-1 Deck dump reminder is due at 12:00 local with the window closing at 16:00 (`dueledger.json`). A report with `key` = the event folder checks it off: sent in the window = on time, after it = late, skipped = not needed. Nothing by 16:00 = missed. Every five minutes Snap also starts the `deckdump-remind.yml` job (workflow_dispatch, `dry_run: false`, Snort's GitHub key for the owner) in any site repo that hasn't reported for 55 minutes, at most once an hour; GitHub's own cron stays as the second way in, and the job never sends twice. `SNAP_DISPATCH=off` stops that (`triggers.json` keeps the last start and GitHub's answer). Alerts: missed or failed due mail, quiet jobs, a job Snap can't start, failed sends of the last day. They show as a red count on the Log pill, a red box under Automated mail and on top of `GET /snap/admin/mail`. That page is plain on purpose: alerts, due vs done per day, sent vs failed, delay after due, sends per flow, and every check-in of the last 48 h (`checkins.jsonl`), with values on hover. "handled" hides an alert (`mailacks.json`). The Log menu switches between Claude's drafts, Automated mail and Both, remembered per browser. Mail lines, check-ins and Snap's outbox lines are kept in memory, so pages never read the files again.

**New talks in a sheet tab** (`AppendTalk`, for Snort). A new talk always gets its own fresh row: the row is opened and filled in one request that Google applies whole or not at all, under one lock per spreadsheet (lineup fixes take the same lock). Existing rows are never written over; a row someone adds by hand at the same moment just ends up one line away.

`GET /snap/linkhealth` answers "n of n live links answer" (503 when they differ), in counts only, for the uptime check; a list page carries `data-rows` so the deploy's link check can tell a list from an empty page.

## Plays: outreach the calendar calls for (`plays.go`)

Everything above starts with a mail that arrived. A play starts with the calendar (Marek 2026-12-09: "propose to send the conferences to past sponsors when new ones are announced, when a quarter comes to an end and especially when a year is closing and people plan budget for the next year"). The **Plays** menu in the header lists what is due, with a count on its pill:

| Play | Opens | Closes | Offers |
|---|---|---|---|
| A new event is announced | when an event folder Snap has not seen appears on a site | 30 days later | that event |
| The quarter is closing | 21 days before the next quarter starts (the first quarter's: 1 January) | 14 days into it | that quarter's events |
| Budgets are being written | 1 October | 1 December | next year's events |
| The year is closing | 1 December | 1 January | next year's events |
| New budgets are live | 5 January | 1 February | this year's events |

Snap only proposes. **Draft the next 10** hands ten companies to Claude as one many-drafts job (one draft per company, never sent); **Later** hides the play for a week; **Done** closes it. A play with no upcoming event to offer is not shown.

Who is written to, past sponsors first: the book (`DATA_DIR/snap/book.json`: `{"companies": [{"name", "domain", "kind": "sponsor" or "lead", "events", "note", "skip"}]}`, companies that sponsored or that talked and never bought), then Snap's own sponsor cards that are still open. A company waits when mail went either way with its people in the last three weeks or a draft to them already sits in Gmail, whoever wrote it (read after every full Gmail read), and the drafter skips one that already has a draft, a deal under way or no working address. **The mail is read before a company is proposed** (`standing.go`, Marek 2026-12-10: the first play proposed former hosts that had said no and a company being acquired, all of it in his mail). Being in the book is not enough. While a play is open, the question routine gets the book's companies eight at a time (an item with `"mode": "vet"` in `GET /api/qa`, instructions included) and answers where each stands today: `open` (a paid offer makes sense), `active` (a deal is under way), `host` (gives a venue, pays no cash) or `no`, with whether it ever paid, one line of why, the latest contact and who to write to. Only `open` companies are proposed, those that paid first, then by latest contact; the menu lists who is left out and why, and how many still wait to be read. The answers are kept in `book-checks.json` and asked again after 45 days. Mark's word wins over the mail: `"standing"` and `"why"` on a line of the book are never checked again. A company listed twice is one company with both notes. Without the question routine nothing can be read and the book is proposed as it is. The book is private and lives on the server only, like `sales.md`: never commit it. `plays.json` keeps the plays, who was handed out and the event folders already seen (the first look after a deploy proposes nothing for events already on the sites).

**Hot is for winning.** Nothing was taken off the plate: a fresh low-priority thread is still hot, last in line. Claude is told that mail which only needs an answer (an invoice status, expenses, paperwork) is low, so it comes after everything that can be won.

## Setup

1. **Gmail API** on the Google Cloud project `sreday-badger-scan`. Enabled on 2026-11-11.
2. **Snap's own OAuth client** (not Snoop's). In Google Cloud Console, open `sreday-badger-scan`, then APIs & Services → Credentials → Create credentials → OAuth client ID. Type: Web application. Name: Snap. Authorized redirect URI: `https://scan.sreday.com/snap/admin/google/callback`. Put its ID and secret in `/opt/badger-scan/env` as `SNAP_GOOGLE_CLIENT_ID` and `SNAP_GOOGLE_CLIENT_SECRET`, then restart.
3. **Connect Google in Snap** (Gmail menu, Connect Google) as mark@sreday.com, and allow "Read your email". The token is Snap's own (`DATA_DIR/snap/google.json`), separate from Snoop's.
4. **Network:** the routine's cloud environment must be allowed to reach `scan.sreday.com` (claude.ai/code, the environment's settings, network access: add the host). Otherwise its proxy refuses the connection ("CONNECT tunnel failed, response 403").
5. **The routine** holds the token from `/opt/badger-scan/data/snap/token` (made on Snap's first start) in its prompt. `SNAP_ROUTINE` in Snout's env is the routine's page, for the Claude menu.

| Variable | Default | |
|---|---|---|
| `SNAP_GOOGLE_CLIENT_ID`, `SNAP_GOOGLE_CLIENT_SECRET` | (none) | Snap's own OAuth client |
| `SNAP_EVERY` | `15m` | How often Snout reads the whole year of Gmail |
| `SNAP_HOT_EVERY` | `1m` | How often Snout looks at the newest mail (the fast lane) |
| `SNAP_READ_TOKEN` | (none) | The reading routine's API token, if not pasted in the Claude menu |
| `SNAP_ROUTINE` | claude.ai/code/routines | The Claude routine's page |
| `SNAP_TEAM_DOMAINS` | sreday.com, conf42.com, llmday.com, platformday.com, promptengineering.rocks, devopsnotdead.com | Threads with only these people go to **Events** |
| `SITE_REPOS` | Snout's | Repos read for lineups and sponsor domains |

## Data

- `DATA_DIR/snap/threads.json` holds one entry per thread: subject, people, dates, the rules' and Claude's read, and Mark's done, snooze and ticks. The bodies of incoming mail are never stored; the queue's excerpts live in memory only. Two texts are kept: Claude's drafts next to what Mark sent in their place (`sends.json`, the newest 80 pairs), and the style notes made from them (`style.json`).
- `runs.json` holds the last 20 Gmail reads, and `claude.json` the routine's last visit.
- `jobs.json` is the draft-job ledger; `outbox.json`, `outbox.jsonl` and `sponsors.json` belong to the gate for automatic sends (see above).
- `mail.jsonl`, `mailflows.json` and `mailkey` are the mail log; `dueledger.json`, `checkins.jsonl`, `triggers.json` and `mailacks.json` are what was due, the check-ins, Snap's job starts and handled alerts (see above).
- `plays.json`, `book.json` and `book-checks.json` belong to the Plays menu (see above); the book and the checks are private.
- `token` is the routine's bearer token; `google.json` and `secret` are Snap's Google connection.

## Learning from Marek's picks (`tuning.go`)

Snap logs every pick on a card (`picks.json`, last 200): one of Claude's three options, **Other** with what Marek typed instead, a snooze, a dead end, a Quick question, an Enrich. When new misses came in (Other, questions), the queue carries a `tuning` job next to `style`: Claude works out why each one missed and rewrites a list of at most 25 standing rules (`tuning.json`). The rules lead the instructions of every later read. The Claude menu shows how often Other was used, the rules (the x deletes one for good) and why the latest ones missed. A thread that got Other twice goes back to Claude at once.

## Quick question and Enrich the thread (`qa.go`, `enrich.go`)

When a company reaches out about sponsoring, hosting or partnering, the card says in one sentence under the subject what the company does and where its offices are (`company_about`, kept per company in `companies.json` next to the background check; offices left out when Claude can't find them). It fills in on Claude's next read of the thread.

The purple pill on a card opens a chat with Claude about that thread: **Ask Claude** fires the routine "Snap: quick question", which searches the mailbox through Snap (`/api/search`) and answers; each follow-up carries the chat so far. After the first answer, **Enrich the thread** has Claude re-wire the card with what the chat established: a new headline, status and three options, applied at once (the wheel changes live, about a minute after the click), a short work-only trace kept on the thread ("From your chat with Claude", fed into every later read; personal or off-topic questions leave no trace) and a lesson, kept with the company's facts or with the standing rules.

## Sorting by hand

Drag a thread onto a tab (or use **Move to** on the thread's card) and it stays there: Claude's later reads never move it back. Each move is also a lesson. The last 40 moves (subject, company, domains, from which tab to which) go out with the queue's instructions, and a thread with someone from a domain Marek has already sorted carries a hint in its excerpt ("Marek files threads with acme.com under sponsors"). They're kept in `DATA_DIR/snap/moves.json`.

## Snoop

Snap and Snoop talk through the `bridge` package, without touching each other's data: see `bridge/README.md` for what each does with the other (Related call, call notes in Claude's reading, promises from calls, Resolve in Snap).

## Anonymized audience lists (`export.go`, `exportluma.go`)

When a sponsor or prospect asks who attends, Claude offers "Send them the anonymized list" on the thread. One click and Snap:

1. reads the registrations of the event they asked about from Luma (`LUMA_API_KEY`, Snout's), keeping only each person's job title and company;
2. has the quick-question routine clean them up (`GET /snap/api/qa`, the item with `"mode": "export"`): generalized titles and proper company names. Claude only ever gets two unrelated lists, never who holds which title;
3. checks by the recipe how well that audience fits them and says so on the card. A list that was asked for always goes out, whatever the check says (Marek 2026-12-10: the check is there to inform him, not to hold a list back); only an audience too small to be anonymous gets no page;
4. puts the two A to Z lists on a private page, `scan.sreday.com/snap/<10 characters>`, with CSV downloads, and has Claude draft the reply with the link.

The Exports menu lists the links: copy, open, kill. A link works for six months; a killed or expired page says the list is no longer available and its lists are deleted from the server. Everything is on the server (`exports.json`, and the clean-up Claude already did in `export-titles.json` and `export-companies.json`), so nothing depends on the machine that deployed it.

**Include a list.** The box next to "Draft with Claude" asks for the list without the words: Snap finds the conversation the request is about, builds the list, and the draft carries its link. The fit check is on the card and under the draft's line in the Log.

The same list starts when Marek asks for it in his own words (`exportask.go`): in "Draft with Claude" ("send Acme the anonymized list for SREday London"), in a card's Other, or with a reply option that promises the list. Snap finds the conversation by the company or person named, builds the list first and then drafts the reply with the link; his words also reach the routine that cleans the list. When the words fit no conversation, or two companies, it asks who the list is for. The drafter itself never builds or attaches a list.

`POST /snap/admin/thread/{id}/export` also takes `event=` (when the thread names none) and `draft=0` (build the page, draft nothing).

**The recipe.** How a list is made is not in this repo: what Claude is told, what a list needs, which events it draws on and what is left out live in a private file on the server, `DATA_DIR/snap/export-recipe.json` (`exportrecipe.go` reads it, again whenever it changes). It is backed up with the rest of the data; the master copy is kept privately. Without the file the option does not show. Never commit a recipe: this repo is public.
