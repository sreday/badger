# Snort by Badger

Push a website's lineup, or speaker headshots, without the sheets or GitHub. At `/snort/` on Snout (admin login).

## Push

- **Tabs**: SRE, LLM, PLATFORM, Conf42 (PEC is left out for now). Each tab lists that brand's upcoming events, soonest first, then the last three past ones. The list is read from the site repos (GitHub's file server, no hourly limit) every 6 hours (**Refresh events** reads it again now).
- **Push** reads the event's tab of the brand's WWW sheet and commits it as the event's lineup file (`<event>/_db/talks.csv` on the in-person sites, `_db/<TOPIC>_<year>.csv` on Conf42's `src`). The site builds itself; the row shows the commit and whether the website is building, live or failed.
- **Nothing from a sheet is ever shown** on a Snort page: no rows, names, counts, tab names or differences. A push answers one of three things: pushed, already up to date, or why it was refused, in Snort's own words.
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
- **Fast track**: Snort checks the mailbox every minute through Snap's Google connection and only reads: the mail stays unread until the very end.

The headshot is made as soon as the mail lands, before anyone clicks: step 1 below runs on its own and the headshot goes to the sites' `speakers/` while the card still waits ("Headshot on the sites"). An unused photo in a repo is fine; when the speaker is added, only the sheet row and the rest are left. If the pictures need a decision, the card shows **Needs you** and goes back to waiting once a creation is picked or a photo dropped.

**Redo a headshot**: type a speaker's name and pick it from the list (every headshot file on the three sites), Snort takes each person's base photo itself (an earlier card, then cfp.ninja's newest proposal with a photo, then the newest fast-track or cfp.ninja mail with the photo attached; the page shows which) and asks for an upload only when it finds none (an upload also replaces a found photo). The headshot is made again the same way (Seedream, the check, all three circles). It replaces the files on the sites (commit "Snort: 1 headshot redone"; the old ones stay in the history); nothing goes to the sheet.

**Add to the website** (or **Add all to the website** for an event) runs the rest, per talk (from step 1 when the headshot is not ready yet):

1. **Headshot.** An existing headshot is reused: the talk's own file on any of the three sites (SREday, LLMday, PLATFORMday), the speaker's raw cut-out on Drive, or, for a solo speaker, their own file. Otherwise the headshot routine edits the photo with ElevenLabs (Seedream 5.5, 3:4, 2K, on a plain grey studio backdrop, two creations, the prompt in `prompt.go`; curly hair may come back up to 20% tidier). The person is cut out of the grey backdrop by a GitHub Actions run (`cutout.go`, `cutout/cut.py`, `.github/workflows/cutout.yml`): the open-source BiRefNet portrait model, then the edge cleaned against the known backdrop, so no grey haze stays in the hair. ElevenLabs' own BiRefNet cut-out is the fallback when the run is refused or has not answered in 15 minutes. Cut-outs are shrunk to 1400 px before Snort works on them (the server has 1 GB). Snort cleans the edges (`defringe.go`; outline smoothing only on the fallback cut-outs), frames the person by the face with the eyes on the sites' eye line (big hair makes the person smaller around the eyes, never moves them), and puts each on the SREday circle; the routine looks at both and picks the better one unless both have a hard fault (then another pair, up to three, then **Needs you**: use creation 1 or 2, or skip). A step that fails for a passing reason (GitHub, the sheet, Gmail, the onboarding form) is retried quietly for 2 hours before it asks. A photo that does not show a person, or a face too small to keep the likeness, goes straight to Needs you.
   - The picked raw cut-out (and the other one, as "(alt)") goes to a private Drive folder, "Snort raw headshots", through Snoop's Google connection. It is the source for every later headshot of that speaker.
   - The headshot is made for every site on its own circle (`compose.go`, a port of the sites' /headshots look; framing measured on the sites' headshots) and committed only where it is missing. A headshot found on one site is moved onto the other circles with the recolour formula (`recolour.go`). PEC is left out of this flow for now (it will be triggered differently).
   - Duos: each person is edited on their own, then both go on one circle (first-named on the left, `A & B.png`). Three or more people are only proposed: Marek clicks **Use it**.
2. **Sheet.** A row under the last row of its track in the event's tab, written as plain text through Snap. One track: the first track. More tracks: the track with the fewest talks so far (the lower number on a tie). Events of several days: first the day with the fewest talks, then that day's quietest track. The status is always `talk`, never keynote or workshop: those are changed by hand.
3. **Push.** The event's lineup, through the Push button's own code. Only if the website matched the sheet before the new row: otherwise someone is typing, and the card asks Marek to check the tab and push. Add all pushes each event once.
4. **Live.** The site build finished.
5. **Onboarding.** The site's own onboarding form (`/<event>/onboarding/`) schedules the email an hour ahead: a Gmail draft, deleting it cancels the send.
6. **Read.** Once the onboarding email is in Sent, the speaker's mail is marked read (never archived).

**The routine budget (`data/snort/budget.json`).** A start of the headshot routine uses the Claude allowance the daily routines share, and every edit handed out is a new pair of pictures on paid credits, so Snort counts on disk (a restart resets nothing):

- Snort starts the routine at most 40 times a UTC day. The page shows a red pill ("Routine limit reached today") while that holds; jobs wait for the next day.
- One photo gets at most 3 paid image rounds and is handed to the routine at most 6 times (edits and checks) in total. The routine is started at most 6 times in a row for a job it never comes for.
- A job that uses up its share stops: the card goes to **Needs you** with the reason. **Try again** gives it a fresh budget.
- When the routine API refuses a start, Snort waits before the next one: 5 minutes, then 10, 20 and so on, at most 6 hours.

The journal has one line per start, per refusal and per stopped job, with counts and a hash of the job only. The limits are constants at the top of `routine.go`.

**Dry tests**: a photo put in `data/snort/test-inbox` on the server (e.g. `gcloud compute scp`) becomes a "Dry tests" card within a minute and runs the real headshot path (routine, Seedream, the cut-out run, the check, compose). Nothing is looked up, saved to Drive or shipped, and Add is refused; the headshots stay in the card's folder as `test-<site>.png`.

Set up: `SNORT_ONBOARDING` (`sreday=<passphrase>,llmday=...,platformday=...`) for the onboarding form; the headshot routine's trigger id and token in `SNORT_ROUTINE=trig_...:<token>` (server settings only, nothing to set up in the page). The routine's own prompt only points it at `GET /snort/api/shots/queue` with Snort's bearer token; the instructions come with the queue. Mail, sheets and Drive come from Snap's and Snoop's Google connections.

## Log

- The board's **Log** shows what happened, newest first: who pushed what and how it ended, headshot drops (sorted or turned away, by file name) and additions, refreshes, and when a website build went live or failed. Each entry links its commit.
- Only Snort's own words and public facts go in, never anything from a sheet. The last 500 entries are kept in `DataDir/snort/log.json`.

## Set up

- `SNORT_FEED`: the Snort feed's web app address with `?key=`. The script is shipped to Marek as `Snort feed.txt`.
- `SNORT_CUTOUT_TOKEN`: a fine-grained token with **Actions: read and write** on `sreday/badger` only, no code access. Snort starts the cut-out runs with it (`cutout.go`, `.github/workflows/cutout.yml`); without it Snort uses ElevenLabs' cut-outs. The run itself authenticates to Snort with the repo secret `SNORT_CUTOUT_KEY` (the server's `data/snort/cutout-key`).
- `SNORT_GITHUB_TOKENS`: `sreday=<token>,conf42=<token>`. Fine-grained tokens, one per owner, with **Contents: read and write** and **Actions: read** on the site repos only (sreday, llmday, platformday; src, static). On the VM, `sudo snort-set-token <owner> <file>` puts one in.
- Both go in `/opt/badger-scan/env`. Then restart.

The server prints counts only. Tests use invented people.
