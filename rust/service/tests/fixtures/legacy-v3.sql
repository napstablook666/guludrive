CREATE TABLE objects (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account TEXT NOT NULL,
    remote TEXT NOT NULL,
    dedup TEXT NOT NULL,
    sha1 TEXT NOT NULL,
    size INTEGER NOT NULL,
    format TEXT NOT NULL,
    off INTEGER NOT NULL,
    length INTEGER NOT NULL,
    unused_at INTEGER NOT NULL,
    state TEXT NOT NULL DEFAULT 'live',
    parts TEXT NOT NULL CHECK(json_valid(parts)),
    UNIQUE(account, remote)
);
CREATE TABLE entries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    parent INTEGER REFERENCES entries(id) ON DELETE CASCADE,
    name TEXT COLLATE BINARY NOT NULL,
    dir INTEGER NOT NULL,
    object INTEGER REFERENCES objects(id),
    size INTEGER NOT NULL DEFAULT 0,
    mtime INTEGER NOT NULL,
    version INTEGER NOT NULL DEFAULT 1,
    content_type TEXT NOT NULL DEFAULT '',
    UNIQUE(parent, name)
);
CREATE TABLE buckets (
    entry INTEGER PRIMARY KEY REFERENCES entries(id) ON DELETE CASCADE,
    album TEXT NOT NULL,
    account TEXT NOT NULL,
    created INTEGER NOT NULL
);
CREATE TABLE jobs (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    path TEXT NOT NULL,
    state TEXT NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    created INTEGER NOT NULL,
    updated INTEGER NOT NULL,
    spool TEXT NOT NULL DEFAULT '',
    carrier TEXT NOT NULL DEFAULT '',
    format TEXT NOT NULL DEFAULT '',
    sha1 TEXT NOT NULL DEFAULT '',
    size INTEGER NOT NULL DEFAULT 0,
    off INTEGER NOT NULL DEFAULT 0,
    length INTEGER NOT NULL DEFAULT 0,
    album TEXT NOT NULL DEFAULT '',
    account TEXT NOT NULL DEFAULT '',
    expected_id INTEGER NOT NULL DEFAULT 0,
    expected_version INTEGER NOT NULL DEFAULT 0,
    content_type TEXT NOT NULL DEFAULT '',
    mtime INTEGER NOT NULL DEFAULT 0,
    object INTEGER REFERENCES objects(id),
    remote TEXT NOT NULL DEFAULT '',
    remote_account TEXT NOT NULL DEFAULT '',
    remote_sha1 TEXT NOT NULL DEFAULT '',
    remote_dedup TEXT NOT NULL DEFAULT '',
    remote_size INTEGER NOT NULL DEFAULT 0
);
INSERT INTO entries(id, parent, name, dir, mtime) VALUES(1, NULL, '', 1, 0);
CREATE TABLE accounts (
    id TEXT PRIMARY KEY,
    email TEXT NOT NULL,
    android_id TEXT NOT NULL,
    master_token TEXT NOT NULL
);
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
PRAGMA user_version=3;
