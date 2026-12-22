# Snort by Badger

Lineups and certificates. Push a website's lineup, or speaker headshots, without the sheets or GitHub, and follow the certificates that go out after each event. At `/snort/` on Snout (admin login).

## Push

- **Tabs**: SRE, LLM, PLATFORM, Conf42 (PEC is left out for now). Each tab lists that brand's upcoming events, soonest first, then the last three past ones. The list is read from the site repos (GitHub's file server, no hourly limit) every 6 hours (**Refresh events** reads it again now).
- **Push** reads the event's tab of the brand's WWW sheet and commits it as the event's lineup file (`<event>/_db/talks.csv` on the in-person sites, `_db/<TOPIC>_<year>.csv` on Conf42's `src`). The site builds itself; the row shows the commit and whether the website shows the lineup yet.
- **Live is what the website shows**, never a GitHub run result (`sitelive.go`). The in-person sites serve each event's lineup at `<event page>talks.csv`: live = that file is the pushed one (or what `main` holds now, when someone pushed again). Conf42 serves no file: live = the event's page shows every talk title. Snort keeps looking for 30 minutes; after that the row says "not on the website yet", and every later look asks the site again, so a build that lands late clears it.
- **Nothing from a sheet is ever shown** on the Push page: no rows, names, counts, tab names or differences. (The Certificates tab is the one exception, agreed 2026-12-10: it lists who gets a certificate, behind the admin login.) A push answers one of three things: pushed, already up to date, or why it was refused, in Snort's own words.
- **The sheets are read through the Snort feed**, an Apps Script deployed by Marek (`SNORT_FEED`, its address with the key). The feed finds the event's tab itself (in-person: "<City> <year> Q<n>"; Conf42: the lineup file's name, e.g. `DEVOPS_2027`) and cuts the email column inside Google. If an email address or a phone number is still left anywhere, it sends nothing. Snort checks again and refuses too. The sheet ids live only in the script.
- **Refused when**: the feed isn't set up, the event has no tab (or two), the sheet's columns don't match the website's file, the tab is empty, or an email address or phone number is left.
- **Byte form**: the same as the sites' files (Google's CSV export): UTF-8, CRLF between rows, LF inside a cell, no newline at the end.

## Headshots

- Drop the finished PNGs on the page. Each one is sorted by the colour behind the face:
  - 1000x1000: SREday (maroon), LLMday (pale green) or PLATFORMday (orange) → `speakers/` of that site. A PEC headshot (rainbow) is turned away for now.
  - Conf42: tagged with its topic in the name, as conf42.com/headshots makes them (`Full Name_obs.png`) → `headshots/` in `conf42/static`, as named. The tag decides, not the colour; the card names the upcoming event that uses the tag, or says it is a new tag.
- When the colour is unclear, you pick where it goes. A file whose name is already on the site replaces it (the card says so).
- **Add headshots** commits them, one commit per site.

## Speakers

The second tab, at `/snort/speakers`. Speakers who send a site's fast-track form, or confirm a talk on cfp.ninja, show up here within about a minute (SREday, LLMday and PLATFORMday; Conf42 and past events are left out).

- **cfp.ninja**: the confirmation itself is the trigger. Every minute Snort reads cfp.ninja's database (read-only login `SNORE_CFP_DB`) for talks whose speakers confirmed attendance, and makes the card with the photo from the proposal (`cfpintake.go`). The "Confirmed - <Name> - <Event>" mail is the double-check: it is matched to the card (same event, same speakers) and gives it its thread for the final mark-read. A mail with no card (the database could not be read) still makes one; a skipped card never comes back.
  - A confirmation (or a mail) for an event Snort does not list yet is not lost: it waits in `data/snort/pending.json` and is tried again every minute and whenever the event list changes, for two weeks.
  - Whatever makes no card is counted by reason code (`skips` in `speakers.json`: `unknown-event`, `other-event` (another organiser's event on cfp.ninja: never waited for), `conf42`, `past-event`, `no-people`, `on-lineup`, `not-a-submission`, `has-card`, `expired`) and logged once, codes and counts only.
  - At start Snort runs the intake's query once and logs `snort: cfp.ninja: start-up check ok` or `START-UP CHECK FAILED (...)`; a refused read (e.g. `42501`, no SELECT right) also shows on the page. The page shows a small "last good read N minutes ago" line when the last good read is older than 15 minutes.
- **Fast track**: Snort checks the mailbox every minute through Snap's Google connection and only reads: the mail stays unread until the very end.
- **Co-speaker asked by mail**: when a speaker on a lineup writes to bring a second speaker, Snap hands the ask over and a card labelled "Co-speaker" appears, with the new person's name, profile and company as the mail gave them (`amend.go`). Nothing changes until "Add co-speaker" is clicked. The click makes the headshot of the two, changes the talk's own row (no row is added), pushes the website and sends the onboarding email to the new person only. With no photo of the new person, the card asks for one to be dropped on it. "Add all" leaves these cards alone. The mail stays Snap's: it answers the asker once the card is done.

The headshot is made as soon as the mail lands, before anyone clicks: step 1 below runs on its own and the headshot goes to the sites' `speakers/` while the card still waits ("Headshot on the sites"). An unused photo in a repo is fine; when the speaker is added, only the sheet row and the rest are left. If the pictures need a decision, the card shows **Needs you** and goes back to waiting once a creation is picked or a photo dropped. While the photo is edited the card has a progress bar: it fills over the normal time of a run (the median of the last 20, `progress.go`) and then says "Finishing up".

**Redo a headshot**: type a speaker's name and pick it from the list (every headshot file on the three sites), Snort takes each person's base photo itself (an earlier card, then cfp.ninja's newest proposal with a photo, then the newest fast-track or cfp.ninja mail with the photo attached; the page shows which) and asks for an upload only when it finds none (an upload also replaces a found photo). The headshot is made again the same way (Seedream, the check, all three circles). It replaces the files on the sites (commit "Snort: 1 headshot redone"; the old ones stay in the history); nothing goes to the sheet.

**Add to the website** (or **Add all to the website** for an event) runs the rest, per talk (from step 1 when the headshot is not ready yet):

1. **Headshot.** An existing headshot is reused: the talk's own file on any of the three sites (SREday, LLMday, PLATFORMday), the speaker's raw cut-out on Drive, or, for a solo speaker, their own file. Otherwise the headshot routine edits the photo with ElevenLabs (Seedream 5.5, 3:4, 2K, on a plain grey studio backdrop, two creations, the prompt in `prompt.go`; curly hair may come back up to 20% tidier). The person is cut out of the grey backdrop by a GitHub Actions run (`cutout.go`, `cutout/cut.py`, `.github/workflows/cutout.yml`): the open-source BiRefNet portrait model, then the edge cleaned against the known backdrop, so no grey haze stays in the hair; a person cut by the creation's bottom or side edge is then continued past it (LaMa, open source, `extend` in `cut.py`), so a tight creation still fills the circle. ElevenLabs' own BiRefNet cut-out is the fallback when the run is refused or has not answered in 15 minutes. The run tells Snort when it fails, so the fallback is used at once. Cut-outs are shrunk to 1400 px while they are read, and all picture work runs outside the server (see "The picture worker" below). Snort cleans the edges (`defringe.go`; outline smoothing only on the fallback cut-outs), frames the person by the face with the eyes on the sites' eye line (the eyes themselves are found by brightness, `eyes.go`, so a fringe, a bald head, hair the colour of skin and black and white photos all hang on the same line; the prompt asks for standard head-and-shoulders proportions whatever the crop of the photo; big hair makes the person smaller around the eyes, never moves them), and puts each on the SREday circle; the routine looks at both and picks the better one unless both have a hard fault (then another pair, up to three, then **Needs you**: use creation 1 or 2, or skip). A step that fails for a passing reason (GitHub, the sheet, Gmail, the onboarding form) is retried quietly for 2 hours before it asks. A photo that does not show a person, or a face too small to keep the likeness, goes straight to Needs you.
   - The picked raw cut-out (and the other one, as "(alt)") goes to a private Drive folder, "Snort raw headshots", through Snoop's Google connection. It is the source for every later headshot of that speaker.
   - The headshot is made for every site on its own circle (`compose.go`, a port of the sites' /headshots look; framing measured on the sites' headshots) and committed only where it is missing. A headshot found on one site is moved onto the other circles with the recolour formula (`recolour.go`). PEC is left out of this flow for now (it will be triggered differently).
   - Duos: each person is edited on their own, then both go on one circle (first-named on the left, `A & B.png`). Three or more people are only proposed: Marek clicks **Use it**.
2. **Sheet.** A row under the last row of its track in the event's tab, written as plain text through Snap. One track: the first track. More tracks: the track with the fewest talks so far (the lower number on a tie). Events of several days: first the day with the fewest talks, then that day's quietest track. The status is always `talk`, never keynote or workshop: those are changed by hand.
3. **Push.** The event's lineup, through the Push button's own code. Always, right after the row (since 2026-12-11; before, a website that differed from the sheet made the card wait for a push by hand). Whatever else is on the tab goes out with it. Add all pushes each event once.
4. **Live.** The website's own lineup file lists the speaker (not a GitHub run result). After 30 minutes without it the card asks, keeps looking, and goes on by itself when the site catches up.
5. **Onboarding.** The site's own onboarding form (`/<event>/onboarding/`) makes the email as a Gmail draft, due an hour ahead; deleting the draft cancels it. **Snort is the only sender**: at the due time its own loop sends the draft through Snap and writes the sent message's id on the card. That the form was asked, and which draft Snort set out to send, are on disk before each is done, so a restart in between neither asks for a second draft nor sends twice (a draft goes out once; a mail found in Sent is taken as the fact). The form's own timer is not relied on. If Snap may not send mail, the card says so at the due time.
6. **Read.** Once the onboarding email is out, the speaker's mail is marked read (never archived).

**Nothing done is never "ok".** Add, Skip, Try again, Use and Add headshots answer 422 with the reason in plain words when they changed nothing (the card is gone, already being added, ...), and the page shows that reason. `routes_test.go` calls every POST route through the real mux with the body the page sends (FormData, a plain form, JSON) and fails for a route that has no case.

**The routine budget (`data/snort/budget.json`).** A start of the headshot routine uses the Claude allowance the daily routines share, and every edit handed out is a new pair of pictures on paid credits, so Snort counts on disk (a restart resets nothing):

- Snort starts the routine at most 40 times a UTC day. The page shows a red pill ("Routine limit reached today") while that holds; jobs wait for the next day.
- One photo gets at most 3 paid image rounds and is handed to the routine at most 6 times (edits and checks) in total. The routine is started at most 6 times in a row for a job it never comes for.
- A job that uses up its share stops: the card goes to **Needs you** with the reason. **Try again** gives it a fresh budget.
- When the routine API refuses a start, Snort waits before the next one: 5 minutes, then 10, 20 and so on, at most 6 hours.

The journal has one line per start, per refusal and per stopped job, with counts and a hash of the job only. The limits are constants at the top of `routine.go`.

**The picture worker.** Everything that decodes, shrinks, cleans or composes a headshot runs outside the server, in a short-lived child process: the same binary started as `badger-scan picture-worker <job folder>` (`pkg/picjob`, `picwork.go`, `guard.go`), one job at a time, one picture decoded at a time. On the server it runs in its own systemd scope with a 300 MB memory cap, no swap and a low CPU weight; elsewhere (a Mac, the tests) it is a plain child that watches its own memory. The server itself only decodes pictures up to 2 megapixels. Until 2026-12-04 this work ran inside the server, and on 2026-12-01 it froze the 1 GB machine twice.

- If the worker is killed or fails, the card says why and the job gets one more try after 10 minutes. After a second failure the card is parked under **Needs you**; Retry starts afresh. The failures are kept in `data/snort/pictures/marks.json`.
- A job that was running when the server restarted also waits 10 minutes: nothing runs right after a start. When the server is asked to stop (a deploy), the worker is told at once, so the stop does not wait for a picture, and that is not counted as a failure.
- Who stops a job: the worker's failures park the **card** (above); the routine's budget (hand-outs, rounds, starts) sets a **photo job** to needs. A parked card is out of the routine's queue, so the two never count the same job at the same time. The worker's one more try is dropped when the routine was handed the photo again meanwhile.
- Once per start the journal says where the worker runs: `picture worker: runs in its own systemd scope, the kernel caps it at 300 MB`, or that it runs as a plain child (then the server has no user systemd to ask: see `loginctl enable-linger badger` and `XDG_RUNTIME_DIR` in the unit).

**Dry tests**: a photo put in `data/snort/test-inbox` on the server (e.g. `gcloud compute scp`) becomes a "Dry tests" card within a minute and runs the real headshot path (routine, Seedream, the cut-out run, the check, compose). Nothing is looked up, saved to Drive or shipped, and Add is refused; the headshots stay in the card's folder as `test-<site>.png`.

Set up: `SNORT_ONBOARDING` (`sreday=<passphrase>,llmday=...,platformday=...`) for the onboarding form; the headshot routine's trigger id and token in `SNORT_ROUTINE=trig_...:<token>` (server settings only, nothing to set up in the page). The routine's own prompt only points it at `GET /snort/api/shots/queue` with Snort's bearer token; the instructions come with the queue. Mail, sheets and Drive come from Snap's and Snoop's Google connections.

## Log

- The board's **Log** shows what happened, newest first: who pushed what and how it ended, headshot drops (sorted or turned away, by file name) and additions, refreshes, and when a pushed lineup showed on the website (or did not within 30 minutes). Each entry links its commit.
- Only Snort's own words and public facts go in, never anything from a sheet. The last 500 entries are kept in `DataDir/snort/log.json`.
- **Transitions** (`transitions.go`): every change of state of a card or of a headshot job is one JSON line in `DataDir/snort/transitions.jsonl`: time, kind, an opaque id (a hash), from, to, a reason code. No names, addresses or file names. The lines stay when a card is deleted with its folder; at 1 MB the file turns over (one earlier file is kept as `.1`). Each line is also in the journal (`snort: transition ...`). To read it: `sudo jq -r '[.at,.kind,.id,.from,.to,.reason]|@tsv' /opt/badger-scan/data/snort/transitions.jsonl`.

## Set up

- `SNORT_FEED`: the Snort feed's web app address with `?key=`. The script is shipped to Marek as `Snort feed.txt`.
- `SNORT_CUTOUT_TOKEN`: a fine-grained token with **Actions: read and write** on `sreday/badger` only, no code access. Snort starts the cut-out runs with it (`cutout.go`, `.github/workflows/cutout.yml`); without it Snort uses ElevenLabs' cut-outs. The run itself authenticates to Snort with the repo secret `SNORT_CUTOUT_KEY` (the server's `data/snort/cutout-key`).
- `SNORT_GITHUB_TOKENS`: `sreday=<token>,conf42=<token>`. Fine-grained tokens, one per owner, with **Contents: read and write** and **Actions: read** on the site repos only (sreday, llmday, platformday; src, static). On the VM, `sudo snort-set-token <owner> <file>` puts one in.
- Both go in `/opt/badger-scan/env`. Then restart.

The server prints counts only. Tests use invented people.

## Certificates

- **By itself, 24 hours after kick-off.** Kick-off is `start_time` of the event's `metadata.yml` in person, 17:00 UTC of the event's day for Conf42. The run repeats daily for a week (late check-ins), then stops. Only events that start after 2026-12-10; older ones can be tried, nothing is issued for them.
- **Who.** Speakers: the event's tab of the lineup sheet (through Snap, which has the emails), no-shows and rows without a title left out, one certificate per talk. In person also everyone checked in on Luma (`luma_evt` of the event's `metadata.yml`) or with a printed badge (the printer's log). A speaker gets the speaker certificate only.
- **The name** (`certs_name.go`) is what was typed, completed from the email address when the address is built like a name and agrees with it. A name that is plainly not one (a single letter, digits, a thing, a placeholder) gets no certificate; a one-letter family name next to a full first name is fine. Nothing is looked up anywhere.
- **Issuing** is certified.fyi's (`certs_api.go`): one issuing key per brand, pasted at the bottom of the tab (certified.fyi says which organisation a key is for; it is kept on the server and never shown). Batches are safe to repeat: the same person and talk never get a second certificate or email. certified.fyi sends the emails at its own pace; Snort reads back which went out.
- **Amending** is the holder's own, once, on certified.fyi. Snort only lists what was changed and what was refused.
- **Without a brand's issuing key** nothing goes out by itself; the event's card says it waits for one.
- **When a run stops** the card says at which step and why, in plain words. It tries again every 30 minutes for a day, then daily. **Finish what's left** issues whoever is waiting, **Run again** collects first (finished people stay finished), **Try without issuing** collects and settles the names only.
- **Fix the name** replaces a certificate that exists (certified.fyi emails the new one), or sets the name for one that does not yet. Someone without an email address gets a box to type it.
- **Privacy**: people's details are in `DATA_DIR/snort/certs/` on the server only; logs and the mail log get counts. The page shows names and masked addresses.
- Every run reports to Snap's mail log as the flow `certificates`.
