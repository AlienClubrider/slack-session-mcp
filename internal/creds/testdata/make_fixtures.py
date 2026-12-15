#!/usr/bin/env python3
"""Builds the fake browser databases the creds tests read.

All values are made up. Run from anywhere: python3 make_fixtures.py <testdata dir>
"""
import hashlib
import os
import shutil
import sqlite3
import sys

from cryptography.hazmat.primitives import padding
from cryptography.hazmat.primitives.ciphers import Cipher, algorithms, modes

OUT = sys.argv[1]
PASSWORD = b"fixture-safe-storage-password"
COOKIE = "xoxd-FAKEcookieValue%2FforTests%3D"
CHROME_SCHEMA = (
    "CREATE TABLE cookies(creation_utc INTEGER NOT NULL,host_key TEXT NOT NULL,"
    "top_frame_site_key TEXT NOT NULL,name TEXT NOT NULL,value TEXT NOT NULL,"
    "encrypted_value BLOB NOT NULL,path TEXT NOT NULL,expires_utc INTEGER NOT NULL,"
    "is_secure INTEGER NOT NULL,is_httponly INTEGER NOT NULL,"
    "UNIQUE (host_key, top_frame_site_key, name, path))"
)


def chrome_encrypt(plain: bytes) -> bytes:
    key = hashlib.pbkdf2_hmac("sha1", PASSWORD, b"saltysalt", 1003, 16)
    padder = padding.PKCS7(128).padder()
    data = padder.update(plain) + padder.finalize()
    # Chromium on macOS uses unauthenticated AES-CBC; the fixture must match it.
    enc = Cipher(algorithms.AES(key), modes.CBC(b" " * 16)).encryptor()  # nosemgrep
    return b"v10" + enc.update(data) + enc.finalize()


def fresh(path):
    for p in (path, path + "-wal", path + "-shm", path + "-journal"):
        if os.path.exists(p):
            os.remove(p)
    os.makedirs(os.path.dirname(path), exist_ok=True)


# Chromium profile: Network/Cookies with an encrypted d cookie. Newer Chromium
# prepends sha256(host) to the plaintext, so the fixture does too.
chrome = os.path.join(OUT, "chromium", "Default", "Network", "Cookies")
fresh(chrome)
db = sqlite3.connect(chrome)
db.execute(CHROME_SCHEMA)
db.execute("INSERT INTO cookies VALUES (1,'.example.com','','d','',?,'/',0,1,1)",
           (chrome_encrypt(b"not-slack"),))
db.execute("INSERT INTO cookies VALUES (2,'.slack.com','','d-s','','','/',0,1,1)")
db.execute("INSERT INTO cookies VALUES (3,'.slack.com','','d','',?,'/',0,1,1)",
           (chrome_encrypt(hashlib.sha256(b".slack.com").digest() + COOKIE.encode()),))
db.commit()
db.close()

# Firefox profile: cookies.sqlite in WAL mode, with the Slack row still only
# in the -wal file (copied while the connection is open, before checkpoint).
ff = os.path.join(OUT, "firefox", "abcd1234.default-release")
ffc = os.path.join(ff, "cookies.sqlite")
fresh(ffc)
db = sqlite3.connect(ffc)
db.execute("PRAGMA journal_mode=WAL")
db.execute("PRAGMA wal_autocheckpoint=0")
db.execute(
    "CREATE TABLE moz_cookies (id INTEGER PRIMARY KEY, originAttributes TEXT NOT NULL DEFAULT '',"
    " name TEXT, value TEXT, host TEXT, path TEXT, expiry INTEGER, lastAccessed INTEGER,"
    " creationTime INTEGER, isSecure INTEGER, isHttpOnly INTEGER,"
    " CONSTRAINT moz_uniqueid UNIQUE (name, host, path, originAttributes))")
db.execute("INSERT INTO moz_cookies (name,value,host,path) VALUES ('d','other','.example.com','/')")
db.commit()
db.execute("PRAGMA wal_checkpoint(TRUNCATE)")
db.execute("INSERT INTO moz_cookies (name,value,host,path) VALUES ('d',?,'.slack.com','/')", (COOKIE,))
db.commit()
snap = os.path.join(OUT, "ffsnap")
os.makedirs(snap, exist_ok=True)
shutil.copy(ffc, os.path.join(snap, "c"))
shutil.copy(ffc + "-wal", os.path.join(snap, "c-wal"))
db.close()
os.replace(os.path.join(snap, "c"), ffc)
os.replace(os.path.join(snap, "c-wal"), ffc + "-wal")
os.rmdir(snap)
for p in (ffc + "-shm",):
    if os.path.exists(p):
        os.remove(p)

# Firefox localStorage for app.slack.com (uncompressed value; the snappy path
# is tested in Go).
ls = os.path.join(ff, "storage", "default", "https+++app.slack.com", "ls", "data.sqlite")
fresh(ls)
db = sqlite3.connect(ls)
db.execute(
    "CREATE TABLE data( key TEXT PRIMARY KEY, utf16_length INTEGER NOT NULL,"
    " conversion_type INTEGER NOT NULL, compression_type INTEGER NOT NULL,"
    " last_access_time INTEGER NOT NULL DEFAULT 0, value BLOB NOT NULL)")
cfg = ('{"teams":{"T0FAKE1":{"token":"xoxc-fake-firefox-token","name":"Acme","url":"https://acme.slack.com/"},'
       '"T0FAKE2":{"token":"xoxc-fake-firefox-token-2","name":"Beta Corp","url":"https://beta.slack.com/"}}}')
db.execute("INSERT INTO data VALUES ('other',1,1,0,0,?)", (b"x",))
db.execute("INSERT INTO data VALUES ('localConfig_v2',?,1,0,0,?)", (len(cfg), cfg.encode()))
db.commit()
db.close()
print("ok")
