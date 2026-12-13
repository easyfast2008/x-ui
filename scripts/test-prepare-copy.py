#!/usr/bin/env python3
"""Offline regression checks for copy preparation, using synthetic data only."""
import json
from pathlib import Path
import runpy
import sqlite3
import tempfile
import unittest
import uuid

prepare = runpy.run_path(str(Path(__file__).with_name("prepare-copy.py")))["prepare"]


class CopyTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.src = Path(tmp.name) / "original.db"
        self.out = self.src.with_name("lab.db")
        self.raw = {"clients": [{"email": "a", "id": str(uuid.uuid4()), "expiryTime": "",
                                 "totalGB": 4096, "custom": 9223372036854775806}]}
        with sqlite3.connect(self.src) as db:
            db.executescript("""
            CREATE TABLE inbounds(id, protocol, port, listen, settings);
            CREATE TABLE client_traffics(inbound_id, email, expiry_time, total, up, down);
            INSERT INTO client_traffics VALUES(1,'a',0,4096,11,22);
            CREATE TABLE settings(key,value);
            INSERT INTO settings VALUES('tgBotToken','old'),('xrayTemplateConfig','old');
            CREATE TABLE users(id,username,password);
            INSERT INTO users VALUES(4,'original','old');
            """)
            db.execute("INSERT INTO inbounds VALUES(1,'vmess',8666,'',?)", (json.dumps(self.raw),))
        db.close()

    def test_isolation(self):
        before = self.src.read_bytes()
        prepare(self.src, self.out, "test-password-only")
        self.assertEqual(self.src.read_bytes(), before)
        with sqlite3.connect(self.out) as db:
            listen, raw = db.execute("SELECT listen,settings FROM inbounds").fetchone()
            self.raw["clients"][0]["expiryTime"] = 0
            self.assertEqual(json.loads(raw), self.raw)
            self.assertEqual(listen, "127.0.0.1")
            self.assertEqual(db.execute("SELECT * FROM users").fetchone(), (4, "lab-admin", "test-password-only"))
            self.assertEqual(db.execute("SELECT up,down FROM client_traffics").fetchone(), (11, 22))
            settings = dict(db.execute("SELECT key,value FROM settings"))
            self.assertEqual(settings["tgBotToken"], "")
            self.assertEqual(settings["webListen"], "127.0.0.1")
            self.assertNotIn("xrayTemplateConfig", settings)
        db.close()
        with self.assertRaises(FileExistsError):
            prepare(self.src, self.out)

    def test_mismatch(self):
        with sqlite3.connect(self.src) as db:
            db.execute("UPDATE client_traffics SET expiry_time=123")
        db.close()
        with self.assertRaises(ValueError):
            prepare(self.src, self.out)
        self.assertFalse(self.out.exists())


if __name__ == "__main__":
    unittest.main()
