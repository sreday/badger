#!/usr/bin/env python3
"""Tests for tools/linkcheck.py against a small fake server on a spare port.

    python3 tools/linkcheck_test.py

The exit code of `verify` is what makes tools/deploy.sh put the old build
back, and it had never been exercised. No network beyond 127.0.0.1.
"""
import contextlib
import http.server
import importlib.util
import io
import json
import os
import sys
import tempfile
import threading
import unittest

sys.dont_write_bytecode = True  # no __pycache__ left in tools/
HERE = os.path.dirname(os.path.abspath(__file__))


def load(base, folder):
    os.environ["LINKCHECK_BASE"], os.environ["LINKCHECK_DIR"] = base, folder
    spec = importlib.util.spec_from_file_location("linkcheck", os.path.join(HERE, "linkcheck.py"))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    mod.START_WAIT = mod.HEALTH_WAIT = 0  # no waiting for a build to start in tests
    return mod


class Fake(http.server.ThreadingHTTPServer):
    """Answers 200 for doors and listed pages, 401 for /snout, 404 for the rest."""

    def __init__(self):
        self.pages = {}
        super().__init__(("127.0.0.1", 0), Handler)


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        code = self.server.pages.get(self.path, 404)
        self.send_response(code)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def log_message(self, *a):
        pass


SECRET_NEW = "a" * 10
SECRET_OLD = "b" * 60  # an early list: also answers at /<secret>


class LinkCheck(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        os.makedirs(os.path.join(self.dir.name, "data", "snap"))
        self.lists([SECRET_NEW, SECRET_OLD])
        self.srv = Fake()
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.addCleanup(self.stop)
        self.lc = load("http://127.0.0.1:%d" % self.srv.server_address[1], self.dir.name)
        self.srv.pages = {p: 200 for p in self.lc.DOORS}
        self.srv.pages["/snout"] = 401  # a password page counts as answering
        for p in ("/snap/" + SECRET_NEW, "/snap/" + SECRET_OLD, "/" + SECRET_OLD):
            self.srv.pages[p] = 200

    def stop(self):
        if self.srv:
            self.srv.shutdown()
            self.srv.server_close()
            self.srv = None

    def lists(self, secrets):
        with open(os.path.join(self.dir.name, "data", "snap", "exports.json"), "w") as f:
            json.dump([{"secret": s} for s in secrets], f)

    def run_mode(self, mode):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            code = self.lc.save() if mode == "save" else self.lc.verify()
        self.out = out.getvalue()
        for secret in (SECRET_NEW, SECRET_OLD):
            self.assertNotIn(secret, self.out, "an address was printed")
        return code

    def test_all_fine(self):
        self.assertEqual(self.run_mode("save"), 0)
        self.assertIn("14 pages noted, 14 answer", self.out)
        self.assertEqual(self.run_mode("verify"), 0)

    def test_sniff_door_is_the_page_that_is_served(self):
        self.assertIn("/sniff", self.lc.DOORS)
        self.assertNotIn("/sniff/", self.lc.DOORS)

    def test_private_link_lost(self):
        self.assertEqual(self.run_mode("save"), 0)
        self.srv.pages["/" + SECRET_OLD] = 404
        self.assertEqual(self.run_mode("verify"), 1)
        self.assertIn("1 private links", self.out)

    def test_private_link_that_was_already_gone_is_not_held_against_the_build(self):
        self.srv.pages["/snap/" + SECRET_NEW] = 410
        self.assertEqual(self.run_mode("save"), 0)
        self.assertEqual(self.run_mode("verify"), 0)

    def test_front_door_dead_after(self):
        self.assertEqual(self.run_mode("save"), 0)
        self.srv.pages["/snoop/"] = 500
        self.assertEqual(self.run_mode("verify"), 1)
        self.assertIn("1 front doors", self.out)

    def test_front_door_dead_before_and_after_fails(self):
        # It used to pass: a page that did not answer before was skipped.
        self.srv.pages["/sniff"] = 404
        self.assertEqual(self.run_mode("save"), 0)
        self.assertIn("1 front doors do not answer on the live build", self.out)
        self.assertEqual(self.run_mode("verify"), 1)

    def test_stuck_tool_fails(self):
        self.assertEqual(self.run_mode("save"), 0)
        self.srv.pages["/healthz"] = 503
        self.assertEqual(self.run_mode("verify"), 1)
        self.assertIn("health page says 503", self.out)

    def test_server_silent_after(self):
        self.assertEqual(self.run_mode("save"), 0)
        self.stop()
        self.assertEqual(self.run_mode("verify"), 1)
        self.assertIn("does not answer", self.out)

    def test_server_silent_before_keeps_the_last_notes(self):
        self.assertEqual(self.run_mode("save"), 0)
        with open(self.lc.STATE) as f:
            good = f.read()
        port = self.srv.server_address[1]
        self.stop()
        self.assertEqual(self.run_mode("save"), 0)  # a sick server must not block the build that fixes it
        self.assertIn("keeping the notes", self.out)
        with open(self.lc.STATE) as f:
            self.assertEqual(f.read(), good)
        # The new build comes up without one private page: caught thanks to the kept notes.
        self.srv = Fake()
        self.srv.pages = {p: 200 for p in self.lc.DOORS}
        self.srv.pages["/snap/" + SECRET_OLD] = self.srv.pages["/" + SECRET_OLD] = 200
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.lc.BASE = "http://127.0.0.1:%d" % self.srv.server_address[1]
        self.assertNotEqual(port, 0)
        self.assertEqual(self.run_mode("verify"), 1)
        self.assertIn("1 private links", self.out)

    def test_missing_data_file_is_a_failure(self):
        os.remove(os.path.join(self.dir.name, "data", "snap", "exports.json"))
        self.assertEqual(self.run_mode("save"), 1)
        self.assertIn("missing or unreadable", self.out)
        self.assertFalse(os.path.exists(self.lc.STATE))
        self.assertEqual(self.run_mode("verify"), 1)

    def test_broken_data_file_is_a_failure(self):
        with open(os.path.join(self.dir.name, "data", "snap", "exports.json"), "w") as f:
            f.write('[{"secret": "abc"')
        self.assertEqual(self.run_mode("save"), 1)
        self.assertEqual(self.run_mode("verify"), 1)

    def test_no_lists_yet_is_fine(self):
        self.lists([])
        self.assertEqual(self.run_mode("save"), 0)
        self.assertEqual(self.run_mode("verify"), 0)


if __name__ == "__main__":
    unittest.main()
