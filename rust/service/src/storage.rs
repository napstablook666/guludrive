use chrono::{DateTime, Utc};
use fs2::FileExt;
use rusqlite::{Connection, OpenFlags, OptionalExtension, params};
use serde::Serialize;
use serde_json::Value;
use std::{
    fs::{self, File, OpenOptions},
    path::{Path, PathBuf},
    sync::Mutex,
    time::Duration,
};

const MAX_CARRIER_OVERHEAD: i64 = 1 << 20;

#[derive(Debug)]
pub(crate) enum StoreError {
    NotFound,
    NotDirectory,
    InvalidPath,
    Corrupt,
    Database,
}

#[derive(Clone, Debug, Serialize)]
pub(crate) struct Entry {
    pub(crate) id: i64,
    pub(crate) path: String,
    pub(crate) name: String,
    #[serde(rename = "isDir")]
    pub(crate) is_dir: bool,
    pub(crate) size: i64,
    #[serde(rename = "modTime")]
    pub(crate) mod_time: DateTime<Utc>,
    pub(crate) version: i64,
    #[serde(rename = "contentType")]
    pub(crate) content_type: String,
    pub(crate) bucket: String,
}

#[derive(Clone, Debug)]
pub(crate) struct Node {
    pub(crate) entry: Entry,
    object: Option<i64>,
}

#[derive(Serialize)]
pub(crate) struct Listing {
    pub(crate) entry: Entry,
    pub(crate) entries: Vec<Entry>,
}

pub(crate) struct Storage {
    root: PathBuf,
    connection: Mutex<Connection>,
    _lock: File,
}

impl Storage {
    pub(crate) fn open(root: PathBuf) -> Result<Self, Box<dyn std::error::Error>> {
        fs::create_dir_all(&root)?;
        let root_meta = fs::symlink_metadata(&root)?;
        if !root_meta.is_dir() || root_meta.file_type().is_symlink() {
            return Err("data directory must be a real directory".into());
        }
        let root = fs::canonicalize(root)?;
        if root.parent().is_none() {
            return Err("data directory cannot be a filesystem root".into());
        }
        #[cfg(unix)]
        fs::set_permissions(&root, std::os::unix::fs::PermissionsExt::from_mode(0o700))?;

        let lock_path = root.join("instance.lock");
        if fs::symlink_metadata(&lock_path)
            .is_ok_and(|meta| !meta.is_file() || meta.file_type().is_symlink())
        {
            return Err("instance.lock must be a regular file".into());
        }
        let lock = OpenOptions::new()
            .create(true)
            .truncate(false)
            .read(true)
            .write(true)
            .open(&lock_path)?;
        if FileExt::try_lock_exclusive(&lock).is_err() {
            return Err("data directory is already in use".into());
        }

        let db_path = root.join("store.db");
        if fs::symlink_metadata(&db_path)
            .is_ok_and(|meta| !meta.is_file() || meta.file_type().is_symlink())
        {
            return Err("store.db must be a regular file".into());
        }
        let mut connection = Connection::open_with_flags(
            &db_path,
            OpenFlags::SQLITE_OPEN_READ_WRITE
                | OpenFlags::SQLITE_OPEN_CREATE
                | OpenFlags::SQLITE_OPEN_FULL_MUTEX,
        )?;
        connection.busy_timeout(Duration::from_millis(5000))?;
        connection.execute_batch(
            "PRAGMA foreign_keys=ON;
             PRAGMA journal_mode=WAL;
             PRAGMA synchronous=FULL;",
        )?;
        let journal: String = connection.pragma_query_value(None, "journal_mode", |row| row.get(0))?;
        if !journal.eq_ignore_ascii_case("wal") {
            return Err("database: WAL mode is unavailable".into());
        }

        let version: i64 = connection.pragma_query_value(None, "user_version", |row| row.get(0))?;
        match version {
            0 => {
                let populated: bool = connection.query_row(
                    "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name NOT GLOB 'sqlite_*')",
                    [],
                    |row| row.get(0),
                )?;
                if populated {
                    return Err("database: unsupported non-empty schema version 0".into());
                }
                let tx = connection.transaction()?;
                tx.execute_batch(
                    "CREATE TABLE objects (
                       id INTEGER PRIMARY KEY AUTOINCREMENT, account TEXT NOT NULL, remote TEXT NOT NULL,
                       dedup TEXT NOT NULL, sha1 TEXT NOT NULL, size INTEGER NOT NULL, format TEXT NOT NULL,
                       off INTEGER NOT NULL, length INTEGER NOT NULL, unused_at INTEGER NOT NULL,
                       state TEXT NOT NULL DEFAULT 'live', parts TEXT NOT NULL CHECK(json_valid(parts)),
                       UNIQUE(account,remote));
                     CREATE TABLE entries (
                       id INTEGER PRIMARY KEY AUTOINCREMENT, parent INTEGER REFERENCES entries(id) ON DELETE CASCADE,
                       name TEXT COLLATE BINARY NOT NULL, dir INTEGER NOT NULL, object INTEGER REFERENCES objects(id),
                       size INTEGER NOT NULL DEFAULT 0, mtime INTEGER NOT NULL, version INTEGER NOT NULL DEFAULT 1,
                       content_type TEXT NOT NULL DEFAULT '', UNIQUE(parent,name));
                     CREATE TABLE buckets (
                       entry INTEGER PRIMARY KEY REFERENCES entries(id) ON DELETE CASCADE,
                       album TEXT NOT NULL, account TEXT NOT NULL, created INTEGER NOT NULL);
                     CREATE TABLE jobs (
                       id TEXT PRIMARY KEY, kind TEXT NOT NULL, path TEXT NOT NULL, state TEXT NOT NULL,
                       error TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL, updated INTEGER NOT NULL,
                       spool TEXT NOT NULL DEFAULT '', carrier TEXT NOT NULL DEFAULT '', format TEXT NOT NULL DEFAULT '',
                       sha1 TEXT NOT NULL DEFAULT '', size INTEGER NOT NULL DEFAULT 0, off INTEGER NOT NULL DEFAULT 0,
                       length INTEGER NOT NULL DEFAULT 0, album TEXT NOT NULL DEFAULT '', account TEXT NOT NULL DEFAULT '',
                       expected_id INTEGER NOT NULL DEFAULT 0, expected_version INTEGER NOT NULL DEFAULT 0,
                       content_type TEXT NOT NULL DEFAULT '', mtime INTEGER NOT NULL DEFAULT 0,
                       object INTEGER REFERENCES objects(id), remote TEXT NOT NULL DEFAULT '',
                       remote_account TEXT NOT NULL DEFAULT '', remote_sha1 TEXT NOT NULL DEFAULT '',
                       remote_dedup TEXT NOT NULL DEFAULT '', remote_size INTEGER NOT NULL DEFAULT 0);
                     INSERT INTO entries(id,parent,name,dir,mtime) VALUES(1,NULL,'',1,0);
                     CREATE TABLE accounts (id TEXT PRIMARY KEY,email TEXT NOT NULL,android_id TEXT NOT NULL,master_token TEXT NOT NULL);
                     CREATE TABLE settings (key TEXT PRIMARY KEY,value TEXT NOT NULL);
                     PRAGMA user_version=3;",
                )?;
                tx.commit()?;
            }
            3 => {
                for table in ["entries", "objects", "buckets", "accounts", "settings"] {
                    let exists: bool = connection.query_row(
                        "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?1)",
                        [table],
                        |row| row.get(0),
                    )?;
                    if !exists {
                        return Err("database: required schema v3 table is missing".into());
                    }
                }
            }
            other => return Err(format!("database: unsupported schema version {other}").into()),
        }

        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            fs::set_permissions(&db_path, PermissionsExt::from_mode(0o600))?;
        }
        let temp = root.join("temp");
        fs::create_dir_all(&temp)?;
        let temp_meta = fs::symlink_metadata(&temp)?;
        if !temp_meta.is_dir() || temp_meta.file_type().is_symlink() {
            return Err("temp must be a real directory".into());
        }
        #[cfg(unix)]
        fs::set_permissions(&temp, std::os::unix::fs::PermissionsExt::from_mode(0o700))?;

        Ok(Self { root, connection: Mutex::new(connection), _lock: lock })
    }

    pub(crate) fn root(&self) -> &Path { &self.root }

    pub(crate) fn lookup(&self, path: &str) -> Result<Node, StoreError> {
        let path = normalize_path(path)?;
        let connection = self.connection.lock().map_err(|_| StoreError::Database)?;
        let mut node = read_root(&connection)?;
        let mut walked = String::new();
        for segment in path.split('/').filter(|segment| !segment.is_empty()) {
            if !node.entry.is_dir { return Err(StoreError::NotDirectory); }
            let id: Option<i64> = connection
                .query_row(
                    "SELECT id FROM entries WHERE parent=?1 AND name=?2 COLLATE BINARY",
                    params![node.entry.id, segment],
                    |row| row.get(0),
                )
                .optional()
                .map_err(|_| StoreError::Database)?;
            let Some(id) = id else { return Err(StoreError::NotFound) };
            walked.push('/');
            walked.push_str(segment);
            node = read_node(&connection, id, &walked, path.split('/').filter(|s| !s.is_empty()).next().unwrap_or(""))?;
        }
        Ok(node)
    }

    pub(crate) fn list(&self, path: &str) -> Result<Listing, StoreError> {
        let node = self.lookup(path)?;
        if !node.entry.is_dir { return Err(StoreError::NotDirectory); }
        let connection = self.connection.lock().map_err(|_| StoreError::Database)?;
        let mut statement = connection
            .prepare("SELECT id FROM entries WHERE parent=?1 ORDER BY name COLLATE BINARY")
            .map_err(|_| StoreError::Database)?;
        let ids = statement
            .query_map([node.entry.id], |row| row.get::<_, i64>(0))
            .map_err(|_| StoreError::Database)?
            .collect::<Result<Vec<_>, _>>()
            .map_err(|_| StoreError::Database)?;
        let bucket = node.entry.bucket.clone();
        let mut entries = Vec::with_capacity(ids.len());
        for id in ids {
            let child_path = if node.entry.path == "/" {
                format!("/{}", read_name(&connection, id)?)
            } else {
                format!("{}/{}", node.entry.path, read_name(&connection, id)?)
            };
            entries.push(read_node(&connection, id, &child_path, &bucket)?.entry);
        }
        Ok(Listing { entry: node.entry, entries })
    }

    pub(crate) fn validate_read(&self, node: &Node) -> Result<(), StoreError> {
        let object_id = node.object.ok_or(StoreError::Corrupt)?;
        let connection = self.connection.lock().map_err(|_| StoreError::Database)?;
        let (account, raw, state): (String, String, String) = connection
            .query_row(
                "SELECT account,parts,state FROM objects WHERE id=?1",
                [object_id],
                |row| Ok((row.get(0)?, row.get(1)?, row.get(2)?)),
            )
            .map_err(|_| StoreError::Corrupt)?;
        if state != "live" { return Err(StoreError::Corrupt); }
        let manifest: Value = serde_json::from_str(&raw).map_err(|_| StoreError::Corrupt)?;
        validate_manifest(&manifest, &account).map_err(|_| StoreError::Corrupt)?;
        let logical_size = manifest.get("logicalSize").and_then(Value::as_i64).ok_or(StoreError::Corrupt)?;
        if logical_size != node.entry.size { return Err(StoreError::Corrupt); }
        let bucket_account: Option<String> = connection
            .query_row(
                "SELECT account FROM buckets WHERE entry=(SELECT id FROM entries WHERE parent=1 AND name=?1 COLLATE BINARY)",
                [&node.entry.bucket],
                |row| row.get(0),
            )
            .optional()
            .map_err(|_| StoreError::Database)?;
        if bucket_account.as_deref() != Some(account.as_str()) { return Err(StoreError::Corrupt); }
        Ok(())
    }
}

fn read_root(connection: &Connection) -> Result<Node, StoreError> {
    let node = read_node(connection, 1, "/", "")?;
    if !node.entry.is_dir || !node.entry.name.is_empty() { return Err(StoreError::Corrupt); }
    Ok(node)
}

fn read_name(connection: &Connection, id: i64) -> Result<String, StoreError> {
    connection
        .query_row("SELECT name FROM entries WHERE id=?1", [id], |row| row.get(0))
        .map_err(|_| StoreError::Database)
}

fn read_node(connection: &Connection, id: i64, path: &str, bucket: &str) -> Result<Node, StoreError> {
    let raw: (Option<i64>, String, i64, Option<i64>, i64, i64, i64, String) = connection
        .query_row(
            "SELECT parent,name,dir,object,size,mtime,version,content_type FROM entries WHERE id=?1",
            [id],
            |row| Ok((row.get(0)?, row.get(1)?, row.get(2)?, row.get(3)?, row.get(4)?, row.get(5)?, row.get(6)?, row.get(7)?)),
        )
        .map_err(|_| StoreError::NotFound)?;
    if (id == 1 && (raw.0.is_some() || !raw.1.is_empty())) || (id != 1 && raw.0.is_none()) || raw.2 < 0 || raw.2 > 1 || raw.4 < 0 || raw.6 < 0 {
        return Err(StoreError::Corrupt);
    }
    let millis = raw.5.div_euclid(1_000_000);
    let mod_time = DateTime::<Utc>::from_timestamp_millis(millis).ok_or(StoreError::Corrupt)?;
    Ok(Node {
        entry: Entry {
            id,
            path: path.to_owned(),
            name: raw.1,
            is_dir: raw.2 == 1,
            size: raw.4,
            mod_time,
            version: raw.6,
            content_type: raw.7,
            bucket: bucket.to_owned(),
        },
        object: raw.3,
    })
}

fn normalize_path(path: &str) -> Result<String, StoreError> {
    if path.is_empty() { return Err(StoreError::InvalidPath); }
    if path == "/" { return Ok(path.to_owned()); }
    if !path.starts_with('/') || path.contains('\\') || path.chars().any(char::is_control) {
        return Err(StoreError::InvalidPath);
    }
    let mut segments = Vec::new();
    for segment in path.split('/') {
        match segment {
            "" | "." => {}
            ".." => return Err(StoreError::InvalidPath),
            value => segments.push(value),
        }
    }
    Ok(if segments.is_empty() { "/".to_owned() } else { format!("/{}", segments.join("/")) })
}

fn validate_manifest(manifest: &Value, account: &str) -> Result<(), ()> {
    if manifest.get("version").and_then(Value::as_i64) != Some(1)
        || manifest.get("logicalSize").and_then(Value::as_i64).is_none_or(|size| size < 0)
    { return Err(()); }
    let logical_size = manifest["logicalSize"].as_i64().ok_or(())?;
    let policy = manifest.get("policy").ok_or(())?;
    if !matches!(policy.get("format").and_then(Value::as_str), Some("bmp" | "mp4"))
        || policy.get("partSize").and_then(Value::as_i64).is_none_or(|size| size <= 0)
    { return Err(()); }
    let parts = manifest.get("parts").and_then(Value::as_array).filter(|parts| !parts.is_empty()).ok_or(())?;
    let mut offset = 0_i64;
    for (index, part) in parts.iter().enumerate() {
        let plan = part.get("plan").ok_or(())?;
        let plan_index = plan.get("index").and_then(Value::as_i64).ok_or(())?;
        let plan_offset = plan.get("offset").and_then(Value::as_i64).ok_or(())?;
        let length = plan.get("length").and_then(Value::as_i64).ok_or(())?;
        let budget = plan.get("budget").and_then(Value::as_i64).ok_or(())?;
        if plan_index != index as i64 || plan_offset != offset || length < 0 || length > logical_size - offset
            || (length == 0 && (logical_size != 0 || parts.len() != 1)) || budget <= 0
            || !matches!(plan.get("kind").and_then(Value::as_str), Some("bmp" | "mp4"))
        { return Err(()); }
        offset = offset.checked_add(length).ok_or(())?;
        let carrier = part.get("carrier").ok_or(())?;
        let carrier_format = carrier.get("format").and_then(Value::as_str).ok_or(())?;
        let carrier_size = carrier.get("size").and_then(Value::as_i64).ok_or(())?;
        let payload_offset = carrier.get("payloadOffset").and_then(Value::as_i64).ok_or(())?;
        let payload_size = carrier.get("payloadSize").and_then(Value::as_i64).ok_or(())?;
        if carrier_format.is_empty() || carrier_size < 0 || carrier_size > budget || payload_offset < 0
            || payload_offset > carrier_size || payload_size != length || payload_size < 0
            || payload_size > carrier_size - payload_offset || carrier_size - payload_size > MAX_CARRIER_OVERHEAD
        { return Err(()); }
        let remote = part.get("remote").ok_or(())?;
        if remote.get("id").and_then(Value::as_str).is_none_or(str::is_empty)
            || remote.get("accountID").and_then(Value::as_str) != Some(account)
            || remote.get("size").and_then(Value::as_i64) != Some(carrier_size)
        { return Err(()); }
        let upload_state = part.get("uploadState").and_then(Value::as_str).ok_or(())?;
        if !matches!(upload_state, "queued" | "packing" | "sealed" | "uploading" | "uncertain" | "confirmed")
            || (upload_state == "confirmed" && remote.get("id").and_then(Value::as_str).is_none_or(str::is_empty))
            || part.get("trashState").and_then(Value::as_str).is_some_and(|state| !state.is_empty())
        { return Err(()); }
    }
    if offset != logical_size { return Err(()); }
    if let Some(states) = manifest.get("albumStates") {
        let states = states.as_object().ok_or(())?;
        for values in states.values() {
            let values = values.as_array().filter(|values| values.len() == parts.len()).ok_or(())?;
            if values.iter().any(|value| !matches!(value.as_str(), Some("" | "attached" | "attaching" | "uncertain"))) { return Err(()); }
        }
    }
    Ok(())
}
