# The server's own scripts

Backup, restore, watchdog and the weekly restore drill of the machine that
runs scan.sreday.com. They used to exist only on the server; they live here
so that they get history, review and tests like everything else.

Nothing private is in this folder. Two files stay on the server only, in
`/opt/badger-scan/backup/`, readable by root alone, and are in no archive:

- `conf`: two lines, `URL=` and `TOKEN=`, the address and token of the small
  web app that receives the backups into a private Drive folder and mails
  the alerts.
- `pass`: the passphrase the backups are encrypted with.

**The passphrase must also be kept in the owner's password manager.** Every
copy on Drive is encrypted with it, and the only other copy is on the very
machine the backups exist to replace: lose the machine without it and the
backups cannot be read. *Whether it is in the password manager today is
still to be confirmed by the owner.* The value never goes into this
repository, a chat, a log or a command line.

## What each file does

| File | When | What |
|---|---|---|
| `backup.sh` | nightly, 03:17 UTC (`badger-backup.timer`) | Packs, encrypts (gpg, AES-256) and sends the night's archives; keeps the recent ones in `backup/out/`; writes `backup/state/last.json`. |
| `restore.sh` | by hand, by the watchdog, by the drill | Puts one app, or everything, back from a night; or unpacks a night into a new folder without touching anything live. |
| `watchdog.sh` | every 5 minutes (`badger-watchdog.timer`) | Badger not answering: one restart after 15 minutes, then an alert; data is never touched for that. An app's data gone, emptied or not parsing, seen twice: that one app is restored from the newest good night, at most once a day, and an alert goes out. |
| `restore-drill.sh` | weekly, Sunday 04:30 UTC (`badger-restore-drill.timer`) | Proves the newest backup restores: unpacks it into a temporary folder, loads every tool from it (`badger-scan --check-data`), compares file counts with live, cleans up, writes `backup/state/drill.json`. Quiet when fine, an alert when not. Never touches live data. |
| `install.sh` | by hand, after these files change | Copies the scripts and units into place, keeping what it replaces. The deploy does not run it. |
| `server_test.sh` | in CI, and by hand | Runs all of the above on a pretend server in a temporary folder. |

### What a night is

The upload used to be one file with everything, and it grew with the
pictures the tools collect (3 MB to 75 MB in two weeks, re-sent whole every
night). Now:

- `badger-data-<date>.tgz.gpg`, every night: the records (JSON, JSONL, CSV,
  keys, settings), the settings file, the web-server and service
  configuration, these scripts. A few MB. It also carries the list of every
  picture that existed that night, with checksums.
- `badger-pictures-<date>.tgz.gpg`: every picture. On the 1st, 8th, 15th and
  22nd, on the first run, and whenever one of those days was missed.
- `badger-pictures-new-<date>.tgz.gpg`, the other nights: only pictures that
  no pictures archive since the last full one holds. No new picture, no
  file. If its upload fails, the next night's file holds them.
- `badger-program-<date>-<id>.gz.gpg`: the program, when it changed.

**A full restore of a night = that night's `badger-data` + the newest
`badger-pictures` dated that night or earlier + every `badger-pictures-new`
from that date up to the night.** `restore.sh` finds them, and checks every
picture against the night's own list before it changes anything: when one is
missing it stops and says which files to fetch.

A file over 30 MB is on Drive as `<name>.part-00`, `<name>.part-01`, ...
`restore.sh` joins parts it finds next to each other; by hand it is
`cat <name>.part-* > <name>`.

Nights before the split are a single `badger-data-<date>.tgz.gpg` with the
pictures inside. `restore.sh` tells the two apart and restores both.

"Picture" means a file with a picture's ending, or any other file over
512 KB that is not `.json`, `.jsonl`, `.csv`, `.txt` or `.md`. Everything
else is a record. `backup.sh` and `snout/checkdata.go` use the same rule.

On the server stay 14 nights of records, the last 3 full pictures archives
and the "new" ones since the oldest of them. Older nights are on Drive.

## Everyday commands (on the server, as root)

```sh
cat /opt/badger-scan/backup/state/last.json       # last night's backup
cat /opt/badger-scan/backup/state/drill.json      # the last restore drill
cat /opt/badger-scan/backup/state/incidents.log   # what the watchdog and the drill did

/opt/badger-scan/backup/restore.sh snore --check          # what the newest night would restore
/opt/badger-scan/backup/restore.sh snore                  # one app back to the newest night
/opt/badger-scan/backup/restore.sh snore 2026-12-06       # ... to that night
/opt/badger-scan/backup/restore.sh all 2026-12-06         # everything; the night must be typed

/opt/badger-scan/backup/restore-drill.sh --dry            # one drill now, without the mail
/opt/badger-scan/badger-scan --check-data /opt/badger-scan/data            # would every tool load this folder?
/opt/badger-scan/badger-scan --check-data /opt/badger-scan/data --names    # ... naming the files that do not
```

Apps for `restore.sh`: `snore snort snap snitch snoop sniff snug scanner all`.
Before it replaces anything it keeps what is there in
`backup/before-restore/<app>-<time>.tgz`, and stops if that copy cannot be
made. Undo: `tar xzf <that file> -C /opt/badger-scan/data`.

## Installing or updating the scripts

From a checkout of this repository on the server (or this folder copied
there):

```sh
sudo bash tools/server/install.sh --dry   # what would change
sudo bash tools/server/install.sh         # do it
```

Every file it replaces is kept in `/opt/badger-scan/backup/replaced/<time>/`;
its last line is the command that puts them back.

## Restoring on a new machine, step by step

You need: the passphrase (password manager), access to the Drive backup
folder, and this repository.

1. **A machine.** Debian, with `gpg`, `tar`, `python3`, `curl` and Caddy;
   a user `badger`; the folder `/opt/badger-scan` owned by it.
2. **The scripts.** Check out this repository and run
   `sudo bash tools/server/install.sh`. It notes that `conf` and `pass` are
   missing; the timers it enables do nothing harmful until they exist.
3. **The passphrase.** Put it in `/opt/badger-scan/backup/pass` (one line),
   then `sudo chmod 600 /opt/badger-scan/backup/pass`. Type or paste it into
   an editor; do not put it on a command line.
4. **The files from Drive**, into `/opt/badger-scan/backup/out/`:
   - the newest `badger-data-<date>.tgz.gpg`;
   - the newest `badger-pictures-<date>.tgz.gpg` dated that night or earlier
     (all its `.part-NN` files);
   - every `badger-pictures-new-<date>.tgz.gpg` from that date up to the
     night;
   - the newest `badger-program-<date>-<id>.gz.gpg`.

   Parts can stay as they are. If the newest night is from before the
   split, the one `badger-data` file (with its parts) is enough.
5. **Unpack, touching nothing yet:**
   ```sh
   sudo /opt/badger-scan/backup/restore.sh all --extract /root/night
   ```
   It says how many of the night's pictures are missing; it must be 0.
6. **The settings and the configuration**, from what was unpacked:
   ```sh
   sudo install -m 600 -o badger -g badger /root/night/opt/badger-scan/env /opt/badger-scan/env
   sudo cp /root/night/etc/caddy/Caddyfile /etc/caddy/Caddyfile
   sudo cp /root/night/etc/systemd/system/badger-scan.service /etc/systemd/system/
   sudo cp -r /root/night/etc/systemd/system/badger-scan.service.d /etc/systemd/system/ 2>/dev/null || true
   ```
7. **The program:**
   ```sh
   cd /opt/badger-scan/backup/out
   sudo sh -c 'gpg --batch --pinentry-mode loopback --passphrase-file ../pass -d badger-program-*.gz.gpg | gunzip > /opt/badger-scan/badger-scan'
   sudo chmod 755 /opt/badger-scan/badger-scan
   ```
   (Or let the next deploy from GitHub install it, once the machine is the
   one the deploy points at.)
8. **Check the data before anything starts:**
   ```sh
   sudo /opt/badger-scan/badger-scan --check-data /root/night/opt/badger-scan/data
   ```
   Every line must end in `ok`.
9. **The data, and start:**
   ```sh
   sudo cp -a /root/night/opt/badger-scan/data /opt/badger-scan/
   sudo chown -R badger:badger /opt/badger-scan/data
   sudo systemctl daemon-reload
   sudo systemctl enable --now badger-scan
   sudo systemctl reload caddy
   curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8081/healthz
   ```
10. **The backup of the new machine.** Create
    `/opt/badger-scan/backup/conf` with the web app's `URL=` and `TOKEN=`
    (mode 600), run `sudo /opt/badger-scan/backup/backup.sh` once and read
    `state/last.json`. Then `sudo rm -r /root/night`.
11. Point the DNS name at the new machine.

## What the receiving web app must accept

It takes only names matching this pattern, and prunes by the date in the
name:

```
^badger-(data-YYYY-MM-DD\.tgz|pictures-(new-)?YYYY-MM-DD\.tgz|program-YYYY-MM-DD-<hex>\.gz)\.gpg(\.part-NN)?$
```

Pruning has to respect what a night needs: a `badger-data` file is only as
good as the full `badger-pictures` file at or before it (up to 8 days older)
and the `badger-pictures-new` files in between. Monthly keeps should be a
`badger-data` and a full `badger-pictures` of the same date (the 1st is
always a full one when that night's backup ran).

## Tests

```sh
bash tools/server/server_test.sh
```

Runs the backup over several pretend nights, restores from them (one app,
everything, a new machine with unjoined parts, a night in the old layout),
runs the drill against good and damaged backups, the watchdog against a
Badger that is down, and the installer. `curl` and `systemctl` are stand-ins
and "Drive" is a folder; `gpg` is the real one where it is installed.
