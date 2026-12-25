#!/usr/bin/env python3
"""A deploy must never break a link that already went out in an email.

tools/deploy.sh copies this file to the server and runs it there, as root:

    linkcheck.py save      before the new build goes in: note what answers now
    linkcheck.py verify    after the restart: every front door must answer and
                           every private page that answered before must answer
                           the same; exit 1 if not (deploy.sh then puts the
                           old build back)

It asks the running server on 127.0.0.1 for every private page it knows
(Snap's anonymized lists, read from the data folder) and for each tool's
front door. It prints counts only, never an address: deploy logs are public.

What it does not let through (each was a blind spot until 2026-12-04):
  - a front door that is dead after the deploy, also when it was dead before
    (a door is in the code, so it must answer; /healthz is one of them, and
    it says 503 when a tool is stuck on its lock);
  - a server that was silent before the deploy: the notes of the last deploy
    are kept, so the private pages are still checked against a good day;
  - a list of private links that is missing or unreadable: that is a
    failure in both modes, never "nothing to check".

tools/linkcheck_test.py tests this file against a small fake server.
"""
import hashlib
import json
import os
import sys
import time
import urllib.error
import urllib.request

BASE = os.environ.get("LINKCHECK_BASE", "http://127.0.0.1:8081")  # the test points these two elsewhere
DIR = os.environ.get("LINKCHECK_DIR", "/opt/badger-scan")
STATE = DIR + "/linkcheck.json"
LISTS = DIR + "/data/snap/exports.json"
HEALTH = "/healthz"
# Sniff's front door is /sniff (the admin list); /sniff/ was never a page and always said 404.
DOORS = ["/robots.txt", HEALTH, "/", "/snout", "/snap/", "/sniff", "/snoop/", "/snitch/", "/snore/", "/snort/", "/snug/", "/snuffle/"]
OLD_LINK = 60  # the first lists' links: 60 characters, with no /snap in front
START_WAIT = 30  # seconds the new build gets to answer at all
HEALTH_WAIT = 30  # and to report every tool's lock free (tools load their data first)


class NoLists(Exception):
    """The file that lists the private links is missing or cannot be read."""


def status(path):
    """The answer after redirects: 200, 401 (a password page), 404, 410... 0 = no answer."""
    try:
        with urllib.request.urlopen(BASE + path, timeout=10) as r:
            return r.status
    except urllib.error.HTTPError as e:
        return e.code
    except Exception:
        return 0


def paths():
    """Every door and private page. Raises NoLists when the private links cannot be read:
    an empty list is fine, a missing or broken file is not (it once counted as a pass)."""
    out = list(DOORS)
    try:
        with open(LISTS) as f:
            lists = json.load(f)
    except (OSError, ValueError):
        raise NoLists()
    if lists is None:
        lists = []
    if not isinstance(lists, list):
        raise NoLists()
    for l in lists:
        s = l.get("secret") if isinstance(l, dict) else None
        if not s:
            continue
        out.append("/snap/" + s)
        if len(s) == OLD_LINK:
            out.append("/" + s)
    # hand-made private pages: one folder per secret under data/pages
    try:
        for name in sorted(os.listdir(DIR + "/data/pages")):
            if len(name) == 10 and os.path.isfile(DIR + "/data/pages/" + name + "/index.html"):
                out.append("/p/" + name + "/")
    except OSError:
        pass
    return out


def key(path):
    return hashlib.sha256(path.encode()).hexdigest()


def works(code):
    return code in (200, 401)


def no_lists():
    print("link check: the list of private links is missing or unreadable (data/snap/exports.json): cannot tell which links must keep working")
    return 1


def save():
    try:
        all_paths = paths()
    except NoLists:
        return no_lists()
    if status("/robots.txt") == 0:
        # A sick server has nothing to say about which pages work. Keep the last
        # deploy's notes so the private pages are still checked after this one.
        print("link check: the live server does not answer; keeping the notes of the last deploy. After this deploy every front door must answer.")
        return 0
    now = {key(p): status(p) for p in all_paths}
    tmp = STATE + ".tmp"
    with open(tmp, "w") as f:
        json.dump(now, f)
    os.replace(tmp, STATE)
    dead = sum(not works(now[key(p)]) for p in DOORS)
    print("link check: %d pages noted, %d answer" % (len(now), sum(works(c) for c in now.values())))
    if dead:
        print("link check: %d front doors do not answer on the live build; the new build must open them" % dead)
    return 0


def verify():
    try:
        all_paths = paths()
    except NoLists:
        return no_lists()
    end = time.time() + START_WAIT  # the new build needs a moment to start
    while status("/robots.txt") != 200:
        if time.time() >= end:
            print("link check: the new build does not answer")
            return 1
        time.sleep(1)
    end = time.time() + HEALTH_WAIT
    while True:
        health = status(HEALTH)
        if health == 200:
            break
        if time.time() >= end:
            print("link check: the new build's health page says %d: a tool is stuck on its lock or did not start" % health)
            return 1
        time.sleep(1)
    try:
        with open(STATE) as f:
            before = json.load(f)
    except (OSError, ValueError):
        before = {}
    dead = broken = checked = 0
    for p in all_paths:
        if p == HEALTH:
            continue
        now = status(p)
        if p in DOORS:
            # A front door is in the code: it must answer, whatever it did before.
            checked += 1
            dead += not works(now)
            continue
        was = before.get(key(p))
        if was is None or not works(was):
            continue
        checked += 1
        broken += now != was
    if dead or broken:
        print("link check: %d front doors do not answer and %d private links people may hold stopped answering" % (dead, broken))
        return 1
    print("link check: the health page is fine, every front door answers and every private link that answered before the deploy still does (%d checked)" % checked)
    return 0


if __name__ == "__main__":
    mode = sys.argv[1] if len(sys.argv) > 1 else ""
    if mode == "save":
        sys.exit(save())
    elif mode == "verify":
        sys.exit(verify())
    else:
        sys.exit("usage: linkcheck.py save|verify")
