#!/usr/bin/env python3
"""Check an offline x-ui database, optionally produce a normalized copy."""
import argparse
import getpass
import secrets
import json
import os
from pathlib import Path
import sqlite3
import sys
import uuid


def unique(pairs):
    obj = {}
    seen = set()
    for key, value in pairs:
        if key.casefold() in seen:
            raise ValueError("ambiguous JSON")
        seen.add(key.casefold())
        obj[key] = value
    return obj


def check(db):
    if db.execute("PRAGMA integrity_check").fetchall() != [("ok",)]:
        raise ValueError("SQLite integrity check failed")
    stats = {}
    for inbound, email, expiry, total, up, down in db.execute(
            "SELECT inbound_id,email,expiry_time,total,up,down FROM client_traffics"):
        if not email:
            continue
        if email.casefold() in stats or any(type(n) is not int or n < 0 for n in (expiry, total, up, down)):
            raise ValueError("duplicate or invalid traffic data")
        stats[email.casefold()] = (inbound, email, expiry, total)
    seen = set()
    edits = []
    issues = 0
    for inbound, raw in db.execute("SELECT id,settings FROM inbounds WHERE protocol IN ('vmess','vless')"):
        settings = json.loads(raw, object_pairs_hook=unique)
        clients = settings.get("clients")
        if not isinstance(clients, list):
            raise ValueError(f"inbound {inbound} missing clients")
        ids = set()
        changed = 0
        for index, client in enumerate(clients):
            try:
                email = client["email"]
                key = email.casefold()
                identity = str(uuid.UUID(client["id"]))
                if (identity != client["id"].lower() or identity == str(uuid.UUID(int=0))
                        or identity in ids or not email or key in seen or email.strip() != email
                        or len(email.encode()) > 254 or ">" in email):
                    raise ValueError()
                ids.add(identity)
                seen.add(key)
                current = stats.get(key)
                blank = client.get("expiryTime") == ""
                expiry = 0 if blank else client.get("expiryTime", 0)
                total = client.get("totalGB", 0)
                if current != (inbound, email, expiry, total) or any(
                        type(n) is not int or n < 0 for n in (expiry, total, client.get("limitIp", 0))):
                    raise ValueError()
                if expiry > 253402300799999 or client.get("limitIp", 0) > 65535:
                    raise ValueError()
                if blank:
                    client["expiryTime"] = 0
                    changed += 1
            except (KeyError, AttributeError, TypeError, ValueError):
                print(f"Review inbound {inbound}, client index {index} for identity or traffic mismatch")
                issues += 1
        if changed:
            print(f"Inbound {inbound} has {changed} confirmed empty expiries")
            edits.append((json.dumps(settings, ensure_ascii=False, allow_nan=False), inbound))
    if issues:
        raise ValueError(f"{issues} unresolved clients. No output written")
    print(f"Checked {len(seen)} named clients. {len(stats.keys()-seen)} other traffic rows retained")
    return edits


def isolate(db, password):
    if len(password) < 16:
        raise ValueError("Use a new lab password of at least 16 characters")
    if db.execute("SELECT COUNT(*) FROM users").fetchone()[0] != 1:
        raise ValueError("Lab mode requires a single panel owner")
    if db.execute("SELECT COUNT(*) FROM inbounds WHERE port IN (54321,62789)").fetchone()[0]:
        raise ValueError("Inbound conflicts with the lab panel or internal API port")
    db.execute("UPDATE users SET username='lab-admin',password=?", (password,))
    db.execute("UPDATE inbounds SET listen='127.0.0.1'")
    # Remove custom template routes, panel keys, bot credentials and old sessions.
    db.execute("DELETE FROM settings WHERE key='xrayTemplateConfig'")
    for key, value in {
        "webListen": "127.0.0.1", "webPort": "54321", "webBasePath": "/",
        "webCertFile": "", "webKeyFile": "", "secret": secrets.token_hex(32),
        "tgBotEnable": "false", "tgBotToken": "", "tgBotChatId": "0", "tgRunTime": ""
    }.items():
        db.execute("DELETE FROM settings WHERE key=?", (key,))
        db.execute("INSERT INTO settings (key,value) VALUES (?,?)", (key, value))


def prepare(source, output=None, lab_password=None):
    if lab_password is not None and not output:
        raise ValueError("Lab preparation requires a new output file")
    src = sqlite3.connect(Path(source).resolve(strict=True).as_uri()+"?mode=ro", uri=True)
    try:
        if not output:
            return check(src)
        fd = os.open(output, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
        os.close(fd)
        try:
            dest = sqlite3.connect(output)
            try:
                src.backup(dest)
                dest.execute("PRAGMA journal_mode=DELETE")
                dest.execute("PRAGMA secure_delete=ON")
                edits = check(dest)
                with dest:
                    dest.executemany("UPDATE inbounds SET settings=? WHERE id=?", edits)
                    if lab_password is not None:
                        isolate(dest, lab_password)
                if check(dest):
                    raise ValueError("normalization incomplete")
            finally:
                dest.close()
        except BaseException:
            Path(output).unlink()
            raise
    finally:
        src.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source")
    parser.add_argument("--output")
    parser.add_argument("--lab", action="store_true", help="Isolate the copy and replace panel credentials")
    args = parser.parse_args()
    if args.lab and (not args.output or not sys.stdin.isatty()):
        parser.error("--lab requires --output and an interactive terminal")
    try:
        password = None
        if args.lab:
            password = getpass.getpass("New lab-admin password: ")
            if password != getpass.getpass("Confirm password: "):
                raise ValueError("Passwords differ")
        prepare(args.source, args.output, password)
    except (ValueError, sqlite3.Error, OSError) as exc:
        sys.exit(str(exc))
