use crate::{
    error::{Error, Result},
    model::{
        AccountView, Album, Bucket, Credential, Entry, Listing, Manifest, Node, UploadSettings,
        now, timestamp,
    },
};
use axum::http::{HeaderMap, StatusCode, header};
use fs2::FileExt;
use rusqlite::{Connection, OpenFlags, OptionalExtension, params};
use serde_json::Value;
use std::{
    fs::{self, File, OpenOptions},
    path::{Path, PathBuf},
    sync::{Mutex, MutexGuard},
    time::Duration,
};

pub(crate) struct Storage {
    root: PathBuf,
    connection: Mutex<Connection>,
    _lock: File,
}

pub(crate) struct WriteIntent {
    pub(crate) id: String,
    pub(crate) path: String,
    pub(crate) existing: Option<Node>,
    pub(crate) parent_id: i64,
    pub(crate) bucket: Bucket,
    pub(crate) content_type: String,
    pub(crate) mtime: i64,
}

impl Storage {
    pub(crate) fn open(root: PathBuf) -> std::result::Result<Self, Box<dyn std::error::Error>> {
        let absolute = std::path::absolute(root)?;
        if absolute.parent().is_none() {
            return Err("data directory must not be a filesystem root".into());
        }
        match fs::symlink_metadata(&absolute) {
            Ok(meta) if !meta.is_dir() || meta.file_type().is_symlink() => {
                return Err("data directory must be a real directory".into());
            }
            Ok(_) => {}
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
            Err(e) => return Err(e.into()),
        }
        let root = canonical_path(&absolute)?;
        if root.parent().is_none() {
            return Err("data directory must not be a filesystem root".into());
        }
        fs::create_dir_all(&root).map_err(|_| "data directory is not writable")?;
        restrict(&root, 0o700)?;
        let lock_path = root.join("instance.lock");
        regular_if_present(&lock_path)?;
        let lock = OpenOptions::new()
            .create(true)
            .truncate(false)
            .read(true)
            .write(true)
            .open(&lock_path)
            .map_err(|_| "data directory is not writable: instance.lock")?;
        restrict(&lock_path, 0o600)?;
        if FileExt::try_lock_exclusive(&lock).is_err() {
            return Err("data directory is already in use".into());
        }
        let db_path = root.join("store.db");
        for suffix in ["", "-wal", "-shm", "-journal"] {
            regular_if_present(&root.join(format!("store.db{suffix}")))?;
        }
        if !db_path.exists() {
            let mut options = OpenOptions::new();
            options.read(true).write(true).create_new(true);
            #[cfg(unix)]
            {
                use std::os::unix::fs::OpenOptionsExt;
                options.mode(0o600);
            }
            drop(
                options
                    .open(&db_path)
                    .map_err(|_| "data directory is not writable: store.db")?,
            );
        }
        restrict(&db_path, 0o600)?;
        let mut connection = Connection::open_with_flags(
            &db_path,
            OpenFlags::SQLITE_OPEN_READ_WRITE
                | OpenFlags::SQLITE_OPEN_CREATE
                | OpenFlags::SQLITE_OPEN_FULL_MUTEX,
        )?;
        connection.busy_timeout(Duration::from_millis(5000))?;
        let version: i64 = connection.pragma_query_value(None, "user_version", |row| row.get(0))?;
        if version == 0 {
            let populated: bool = connection.query_row("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name NOT GLOB 'sqlite_*')", [], |r| r.get(0))?;
            if populated {
                return Err("database: unsupported non-empty schema version 0".into());
            }
        } else if version != 3 {
            return Err(format!("database: unsupported schema version {version}").into());
        }
        connection.execute_batch(
            "PRAGMA foreign_keys=ON; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;",
        )?;
        let journal: String = connection.pragma_query_value(None, "journal_mode", |r| r.get(0))?;
        if !journal.eq_ignore_ascii_case("wal") {
            return Err("database: WAL mode is unavailable".into());
        }
        if version == 0 {
            let tx = connection.transaction()?;
            tx.execute_batch(include_str!("schema.sql"))?;
            tx.commit()?;
        } else {
            // Preparing the complete projections checks v3 without migrating it.
            for query in [
                "SELECT parent,name,dir,object,size,mtime,version,content_type FROM entries",
                "SELECT account,remote,dedup,sha1,size,format,off,length,unused_at,state,parts FROM objects",
                "SELECT entry,album,account,created FROM buckets",
                "SELECT id,email,android_id,master_token FROM accounts",
                "SELECT key,value FROM settings",
                "SELECT id,kind,path,state,spool,carrier,account,object,expected_id,expected_version FROM jobs",
            ] {
                connection.prepare(query)?;
            }
        }
        let integrity: String = connection.query_row("PRAGMA quick_check", [], |r| r.get(0))?;
        if integrity != "ok" {
            return Err("database: integrity check failed; preserve the data directory".into());
        }
        lookup_in(&connection, "/").map_err(|_| "database: invalid root entry")?;
        for suffix in ["", "-wal", "-shm"] {
            let path = root.join(format!("store.db{suffix}"));
            if path.exists() {
                restrict(&path, 0o600)?;
            }
        }
        let temp = root.join("temp");
        match fs::symlink_metadata(&temp) {
            Ok(meta) if !meta.is_dir() || meta.file_type().is_symlink() => {
                return Err("temp must be a real directory".into());
            }
            Ok(_) => {}
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => fs::create_dir(&temp)?,
            Err(e) => return Err(e.into()),
        }
        restrict(&temp, 0o700)?;
        Ok(Self {
            root,
            connection: Mutex::new(connection),
            _lock: lock,
        })
    }

    pub(crate) fn root(&self) -> &Path {
        &self.root
    }

    fn connection(&self) -> Result<MutexGuard<'_, Connection>> {
        self.connection.lock().map_err(|_| Error::database())
    }

    pub(crate) fn lookup(&self, path: &str) -> Result<Node> {
        let connection = self.connection()?;
        lookup_in(&connection, &normalize_path(path)?)
    }

    pub(crate) fn list(&self, path: &str) -> Result<Listing> {
        let connection = self.connection()?;
        let node = lookup_in(&connection, &normalize_path(path)?)?;
        let entries = if node.entry.is_dir {
            children_in(&connection, &node)?
                .into_iter()
                .map(|n| n.entry)
                .collect()
        } else {
            Vec::new()
        };
        Ok(Listing {
            entry: node.entry,
            entries,
        })
    }

    pub(crate) fn walk(&self, path: &str, depth: usize) -> Result<Vec<Entry>> {
        let connection = self.connection()?;
        let root = lookup_in(&connection, &normalize_path(path)?)?;
        let mut queue = vec![(root, 0)];
        let mut seen = std::collections::HashSet::new();
        let mut result = Vec::new();
        let mut index = 0;
        while index < queue.len() {
            let (node, level) = &queue[index];
            if !seen.insert(node.entry.id) {
                return Err(Error::corrupt());
            }
            if node.entry.is_dir && *level < depth {
                let children = children_in(&connection, node)?;
                let next = *level + 1;
                queue.extend(children.into_iter().map(|child| (child, next)));
            }
            result.push(queue[index].0.entry.clone());
            index += 1;
        }
        Ok(result)
    }

    pub(crate) fn manifest(&self, node: &Node) -> Result<Manifest> {
        if node.entry.is_dir {
            return Err(Error::conflict());
        }
        let connection = self.connection()?;
        let (account, raw, state): (String, String, String) = connection
            .query_row(
                "SELECT account,parts,state FROM objects WHERE id=?1",
                [node.object.ok_or_else(Error::corrupt)?],
                |row| Ok((row.get(0)?, row.get(1)?, row.get(2)?)),
            )
            .map_err(|_| Error::corrupt())?;
        if state != "live" {
            return Err(Error::new(StatusCode::SERVICE_UNAVAILABLE, "object_busy"));
        }
        let manifest: Manifest = serde_json::from_str(&raw).map_err(|_| Error::corrupt())?;
        manifest.validate_read(&account)?;
        if manifest.logical_size != node.entry.size
            || bucket_in(&connection, &node.entry.path)?.album.account_id != account
        {
            return Err(Error::corrupt());
        }
        Ok(manifest)
    }

    pub(crate) fn setting(&self, key: &str) -> Result<Option<String>> {
        let connection = self.connection()?;
        setting_in(&connection, key)
    }

    pub(crate) fn save_settings(&self, values: &[(&str, &str)]) -> Result<()> {
        let mut connection = self.connection()?;
        let tx = connection.transaction()?;
        for (key, value) in values {
            tx.execute("INSERT INTO settings(key,value) VALUES(?1,?2) ON CONFLICT(key) DO UPDATE SET value=excluded.value", params![key, value])?;
        }
        tx.commit()?;
        Ok(())
    }

    pub(crate) fn credentials(&self) -> Result<Vec<Credential>> {
        let connection = self.connection()?;
        let mut statement = connection
            .prepare("SELECT id,email,android_id,master_token FROM accounts LIMIT 257")?;
        let accounts = statement
            .query_map([], |row| {
                Ok(Credential {
                    id: row.get(0)?,
                    email: row.get(1)?,
                    android_id: row.get(2)?,
                    master_token: row.get(3)?,
                })
            })?
            .collect::<std::result::Result<Vec<_>, _>>()?;
        if accounts.len() > 256 {
            return Err(Error::corrupt());
        }
        for c in &accounts {
            if !hexadecimal(&c.id, 32)
                || !hexadecimal(&c.android_id, 8)
                || c.email.len() > 320
                || c.email.parse::<email_address::EmailAddress>().is_err()
                || c.master_token.is_empty()
                || c.master_token.len() > 16384
                || !c.master_token.bytes().all(|b| (33..=126).contains(&b))
            {
                return Err(Error::corrupt());
            }
        }
        let selected = setting_in(&connection, "google.selected_account")?.unwrap_or_default();
        if !selected.is_empty() && !accounts.iter().any(|c| c.id == selected) {
            return Err(Error::corrupt());
        }
        Ok(accounts)
    }

    pub(crate) fn accounts(&self) -> Result<Vec<AccountView>> {
        let selected = self.setting("google.selected_account")?.unwrap_or_default();
        let mut accounts: Vec<_> = self
            .credentials()?
            .into_iter()
            .map(|c| AccountView {
                selected: selected == c.id,
                id: c.id,
                email: c.email,
            })
            .collect();
        accounts.sort_by(|a, b| a.email.cmp(&b.email));
        Ok(accounts)
    }

    pub(crate) fn select_account(&self, id: &str) -> Result<()> {
        if !self.credentials()?.iter().any(|c| c.id == id) {
            return Err(Error::not_found());
        }
        self.save_settings(&[("google.selected_account", id)])
    }

    pub(crate) fn remove_account(&self, id: &str) -> Result<()> {
        let mut connection = self.connection()?;
        let tx = connection.transaction()?;
        let exists: bool = tx.query_row(
            "SELECT EXISTS(SELECT 1 FROM accounts WHERE id=?1)",
            [id],
            |r| r.get(0),
        )?;
        if !exists {
            return Err(Error::not_found());
        }
        let referenced: bool = tx.query_row("SELECT EXISTS(SELECT 1 FROM buckets WHERE account=?1) OR EXISTS(SELECT 1 FROM objects WHERE account=?1) OR EXISTS(SELECT 1 FROM jobs WHERE (account=?1 OR remote_account=?1) AND state NOT IN ('published','aborted','failed','conflict'))", [id], |r| r.get(0))?;
        if referenced {
            return Err(Error::conflict());
        }
        tx.execute("DELETE FROM accounts WHERE id=?1", [id])?;
        tx.execute(
            "DELETE FROM settings WHERE key='google.selected_account' AND value=?1",
            [id],
        )?;
        tx.commit()?;
        Ok(())
    }

    pub(crate) fn upload_settings(&self) -> Result<UploadSettings> {
        let connection = self.connection()?;
        let mut settings = UploadSettings::default();
        if let Some(value) = setting_in(&connection, "upload.large_file_format")? {
            settings.large_file_format = value;
        }
        if let Some(value) = setting_in(&connection, "upload.mp4_part_size")? {
            settings.mp4_part_size = value.parse().map_err(|_| Error::corrupt())?;
        }
        if let Some(value) = setting_in(&connection, "upload.bmp_part_size")? {
            settings.bmp_part_size = value.parse().map_err(|_| Error::corrupt())?;
        }
        settings.validate().map_err(|_| Error::corrupt())?;
        Ok(settings)
    }

    pub(crate) fn buckets(&self) -> Result<Vec<Bucket>> {
        let connection = self.connection()?;
        let mut statement = connection.prepare("SELECT e.id,e.name,b.album,b.account,b.created FROM buckets b JOIN entries e ON e.id=b.entry WHERE e.parent=1 AND e.dir=1 ORDER BY e.name COLLATE BINARY")?;
        let raw = statement
            .query_map([], |r| {
                Ok((
                    r.get::<_, i64>(0)?,
                    r.get::<_, String>(1)?,
                    r.get::<_, String>(2)?,
                    r.get::<_, String>(3)?,
                    r.get::<_, i64>(4)?,
                ))
            })?
            .collect::<std::result::Result<Vec<_>, _>>()?;
        raw.into_iter()
            .map(|(id, name, album, account, created)| {
                Ok(Bucket {
                    id,
                    name,
                    album: Album {
                        id: album,
                        account_id: account,
                    },
                    created_at: timestamp(created)?,
                })
            })
            .collect()
    }

    pub(crate) fn mkdir(&self, path: &str) -> Result<Entry> {
        let path = normalize_path(path)?;
        if path == "/" {
            return Err(Error::conflict());
        }
        let mut connection = self.connection()?;
        let tx = connection.transaction()?;
        if optional_lookup(&tx, &path)?.is_some() {
            return Err(Error::conflict());
        }
        let (parent_path, name) = split_parent(&path)?;
        let parent = lookup_in(&tx, parent_path).map_err(parent_error)?;
        if !parent.entry.is_dir {
            return Err(Error::conflict());
        }
        let selected = if parent.entry.id == 1 {
            let id = setting_in(&tx, "google.selected_account")?
                .filter(|v| !v.is_empty())
                .ok_or_else(|| Error::new(StatusCode::BAD_GATEWAY, "google_auth_failed"))?;
            let exists: bool = tx.query_row(
                "SELECT EXISTS(SELECT 1 FROM accounts WHERE id=?1)",
                [&id],
                |r| r.get(0),
            )?;
            if !exists {
                return Err(Error::corrupt());
            }
            Some(id)
        } else {
            None
        };
        let created = now();
        tx.execute(
            "INSERT INTO entries(parent,name,dir,mtime) VALUES(?1,?2,1,?3)",
            params![parent.entry.id, name, created],
        )?;
        let id = tx.last_insert_rowid();
        if let Some(account) = selected {
            tx.execute(
                "INSERT INTO buckets(entry,album,account,created) VALUES(?1,'',?2,?3)",
                params![id, account, created],
            )?;
        }
        touch(&tx, parent.entry.id)?;
        let entry = read_node(&tx, id, &path)?.entry;
        tx.commit()?;
        Ok(entry)
    }

    pub(crate) fn remove(&self, path: &str, headers: &HeaderMap) -> Result<()> {
        let path = normalize_path(path)?;
        if path == "/" {
            return Err(Error::invalid());
        }
        let mut connection = self.connection()?;
        let tx = connection.transaction()?;
        let node = lookup_in(&tx, &path)?;
        check_conditions(Some(&node), headers)?;
        tx.execute("DELETE FROM entries WHERE id=?1", [node.entry.id])?;
        touch(&tx, node.parent.ok_or_else(Error::corrupt)?)?;
        tx.commit()?;
        Ok(())
    }

    pub(crate) fn transfer(
        &self,
        source: &str,
        destination: &str,
        moving: bool,
        overwrite: bool,
        recursive: bool,
        headers: &HeaderMap,
    ) -> Result<(Entry, bool)> {
        let source = normalize_path(source)?;
        let destination = normalize_path(destination)?;
        if source == "/"
            || destination == "/"
            || source == destination
            || destination.starts_with(&(source.clone() + "/"))
            || source.starts_with(&(destination.clone() + "/"))
        {
            return Err(Error::invalid());
        }
        let mut connection = self.connection()?;
        let tx = connection.transaction()?;
        let node = lookup_in(&tx, &source)?;
        check_conditions(Some(&node), headers)?;
        if node.entry.is_dir && !recursive && !moving {
            return Err(Error::unsupported("recursive_copy_required"));
        }
        let (parent_path, name) = split_parent(&destination)?;
        let parent = lookup_in(&tx, parent_path).map_err(parent_error)?;
        if !parent.entry.is_dir || (parent.entry.id == 1 && !node.entry.is_dir) {
            return Err(Error::conflict());
        }
        // A bucket rename keeps its original account. Cross-account references are never published.
        let rename_bucket = moving && node.parent == Some(1) && parent.entry.id == 1;
        if !rename_bucket {
            if parent.entry.id == 1 {
                return Err(Error::unsupported("bucket_copy_not_implemented"));
            }
            let src = bucket_in(&tx, &source)?;
            let dst = bucket_in(&tx, &destination)?;
            if src.album.account_id != dst.album.account_id {
                return Err(Error::unsupported("cross_account_transfer_unsupported"));
            }
        }
        let target = optional_lookup(&tx, &destination)?;
        let created = target.is_none();
        if let Some(target) = target {
            if !overwrite {
                return Err(Error::new(
                    StatusCode::PRECONDITION_FAILED,
                    "precondition_failed",
                ));
            }
            tx.execute("DELETE FROM entries WHERE id=?1", [target.entry.id])?;
        }
        let id = if moving {
            tx.execute(
                "UPDATE entries SET parent=?1,name=?2 WHERE id=?3",
                params![parent.entry.id, name, node.entry.id],
            )?;
            node.entry.id
        } else {
            let mut queue = vec![(node.clone(), parent.entry.id, destination.clone())];
            let mut seen = std::collections::HashSet::new();
            let mut root_id = 0;
            let mut index = 0;
            while index < queue.len() {
                let (old, new_parent, new_path) = queue[index].clone();
                if !seen.insert(old.entry.id) {
                    return Err(Error::corrupt());
                }
                let new_name = split_parent(&new_path)?.1;
                tx.execute("INSERT INTO entries(parent,name,dir,object,size,mtime,version,content_type) VALUES(?1,?2,?3,?4,?5,?6,1,?7)", params![new_parent, new_name, old.entry.is_dir, old.object, old.entry.size, old.mtime, old.entry.content_type])?;
                let new_id = tx.last_insert_rowid();
                if index == 0 {
                    root_id = new_id;
                }
                if old.entry.is_dir && recursive {
                    for child in children_in(&tx, &old)? {
                        let path = format!("{new_path}/{}", child.entry.name);
                        queue.push((child, new_id, path));
                    }
                }
                index += 1;
            }
            root_id
        };
        touch(&tx, parent.entry.id)?;
        if moving {
            touch(&tx, node.parent.ok_or_else(Error::corrupt)?)?;
        }
        let result = read_node(&tx, id, &destination)?.entry;
        tx.commit()?;
        Ok((result, created))
    }

    pub(crate) fn begin_write(
        &self,
        id: String,
        path: &str,
        spool: &Path,
        content_type: String,
        headers: &HeaderMap,
    ) -> Result<WriteIntent> {
        let path = normalize_path(path)?;
        let (parent_path, _) = split_parent(&path)?;
        if parent_path == "/" {
            return Err(Error::invalid());
        }
        let connection = self.connection()?;
        let parent = lookup_in(&connection, parent_path).map_err(parent_error)?;
        if !parent.entry.is_dir {
            return Err(Error::conflict());
        }
        let existing = optional_lookup(&connection, &path)?;
        check_conditions(existing.as_ref(), headers)?;
        if existing.as_ref().is_some_and(|n| n.entry.is_dir) {
            return Err(Error::conflict());
        }
        let bucket = bucket_in(&connection, &path)?;
        let mtime = now();
        connection.execute("INSERT INTO jobs(id,kind,path,state,created,updated,spool,account,album,expected_id,expected_version,content_type,mtime) VALUES(?1,'write',?2,'receiving',?3,?3,?4,?5,?6,?7,?8,?9,?3)", params![id, path, mtime, spool.to_string_lossy(), bucket.album.account_id, bucket.album.id, existing.as_ref().map(|n| n.entry.id).unwrap_or(0), existing.as_ref().map(|n| n.entry.version).unwrap_or(0), content_type])?;
        Ok(WriteIntent {
            id,
            path,
            existing,
            parent_id: parent.entry.id,
            bucket,
            content_type,
            mtime,
        })
    }

    pub(crate) fn job_state(&self, id: &str, state: &str) -> Result<()> {
        self.connection()?.execute(
            "UPDATE jobs SET state=?1,updated=?2 WHERE id=?3 AND state<>'published'",
            params![state, now(), id],
        )?;
        Ok(())
    }

    #[cfg(test)]
    pub(crate) fn seal_job(
        &self,
        intent: &WriteIntent,
        carrier: &Path,
        manifest: &Manifest,
    ) -> Result<()> {
        let part = &manifest.parts[0];
        self.connection()?.execute("UPDATE jobs SET state='sealed',carrier=?1,format=?2,sha1=?3,size=?4,off=?5,length=?6,updated=?7 WHERE id=?8", params![carrier.to_string_lossy(), part.carrier.format, part.carrier.sha1, part.carrier.size, part.carrier.payload_offset, part.carrier.payload_size, now(), intent.id])?;
        Ok(())
    }

    pub(crate) fn record_remote(&self, intent: &WriteIntent, manifest: &Manifest) -> Result<i64> {
        let mut connection = self.connection()?;
        let tx = connection.transaction()?;
        let part = &manifest.parts[0];
        let raw = serde_json::to_string(manifest).map_err(|_| Error::database())?;
        // Scalar columns retain Go's logical group identity; parts contains the carrier receipt.
        tx.execute("INSERT INTO objects(account,remote,dedup,sha1,size,format,off,length,unused_at,state,parts) VALUES(?1,?2,'',?3,?4,'parts-v1',0,?4,0,'staging',?5)", params![intent.bucket.album.account_id, format!("group:{}", intent.id), part.carrier.sha1, manifest.logical_size, raw])?;
        let object = tx.last_insert_rowid();
        tx.execute("UPDATE jobs SET object=?1,state='uploaded',remote=?2,remote_account=?3,remote_sha1=?4,remote_dedup=?5,remote_size=?6,updated=?7 WHERE id=?8", params![object, part.remote.id, part.remote.account_id, part.remote.sha1, part.remote.dedup_key, part.remote.size, now(), intent.id])?;
        tx.commit()?;
        Ok(object)
    }

    pub(crate) fn record_album(
        &self,
        intent: &WriteIntent,
        album: &str,
        object: i64,
        manifest: &Manifest,
    ) -> Result<()> {
        let mut connection = self.connection()?;
        let tx = connection.transaction()?;
        tx.execute(
            "UPDATE objects SET parts=?1 WHERE id=?2",
            params![
                serde_json::to_string(manifest).map_err(|_| Error::database())?,
                object
            ],
        )?;
        tx.execute(
            "UPDATE buckets SET album=?1 WHERE entry=?2 AND account=?3",
            params![album, intent.bucket.id, intent.bucket.album.account_id],
        )?;
        tx.execute(
            "UPDATE jobs SET album=?1,state='attached',updated=?2 WHERE id=?3",
            params![album, now(), intent.id],
        )?;
        tx.commit()?;
        Ok(())
    }

    pub(crate) fn publish(
        &self,
        intent: &WriteIntent,
        object: i64,
        manifest: &Manifest,
    ) -> Result<Entry> {
        manifest.validate_read(&intent.bucket.album.account_id)?;
        let mut connection = self.connection()?;
        let tx = connection.transaction()?;
        let current = optional_lookup(&tx, &intent.path)?;
        if current.as_ref().map(|n| (n.entry.id, n.entry.version))
            != intent
                .existing
                .as_ref()
                .map(|n| (n.entry.id, n.entry.version))
        {
            return Err(Error::conflict());
        }
        let parent = lookup_in(&tx, split_parent(&intent.path)?.0)?;
        if parent.entry.id != intent.parent_id
            || bucket_in(&tx, &intent.path)?.id != intent.bucket.id
        {
            return Err(Error::conflict());
        }
        if let Some(old) = &intent.existing {
            tx.execute("UPDATE entries SET object=?1,size=?2,mtime=?3,content_type=?4,version=version+1 WHERE id=?5", params![object, manifest.logical_size, intent.mtime, intent.content_type, old.entry.id])?;
        } else {
            tx.execute("INSERT INTO entries(parent,name,dir,object,size,mtime,content_type) VALUES(?1,?2,0,?3,?4,?5,?6)", params![intent.parent_id, split_parent(&intent.path)?.1, object, manifest.logical_size, intent.mtime, intent.content_type])?;
        }
        tx.execute("UPDATE objects SET state='live' WHERE id=?1", [object])?;
        tx.execute(
            "UPDATE jobs SET state='published',error='',updated=?1 WHERE id=?2",
            params![now(), intent.id],
        )?;
        touch(&tx, intent.parent_id)?;
        let entry = lookup_in(&tx, &intent.path)?.entry;
        tx.commit()?;
        Ok(entry)
    }

    pub(crate) fn recover(&self) -> Result<()> {
        let mut connection = self.connection()?;
        let tx = connection.transaction()?;
        // Never replay remote mutations or publish an interrupted write on startup.
        tx.execute("UPDATE jobs SET state='aborted',error='interrupted before remote dispatch',updated=?1 WHERE kind='write' AND state IN ('receiving','sealed')", [now()])?;
        tx.execute("UPDATE jobs SET state='uncertain',error='remote result requires reconciliation',updated=?1 WHERE (kind='write' AND state IN ('uploading','uploaded','attaching','attached')) OR (kind='album' AND state IN ('creating','attaching')) OR (kind='gc' AND state='trashing')", [now()])?;
        let raw = {
            let mut statement = tx.prepare("SELECT id,parts FROM objects WHERE EXISTS(SELECT 1 FROM json_each(objects.parts,'$.parts') WHERE json_extract(value,'$.uploadState')='uploading' OR json_extract(value,'$.albumState')='attaching' OR json_extract(value,'$.trashState')='trashing')")?;
            statement
                .query_map([], |r| Ok((r.get::<_, i64>(0)?, r.get::<_, String>(1)?)))?
                .collect::<std::result::Result<Vec<_>, _>>()?
        };
        for (id, raw) in raw {
            let mut value: Value = serde_json::from_str(&raw).map_err(|_| Error::corrupt())?;
            for part in value["parts"].as_array_mut().ok_or_else(Error::corrupt)? {
                for (key, active) in [
                    ("uploadState", "uploading"),
                    ("albumState", "attaching"),
                    ("trashState", "trashing"),
                ] {
                    if part[key] == active {
                        part[key] = Value::String("uncertain".into());
                    }
                }
            }
            if let Some(states) = value.get_mut("albumStates").and_then(Value::as_object_mut) {
                for values in states.values_mut() {
                    for v in values.as_array_mut().ok_or_else(Error::corrupt)? {
                        if v == "attaching" {
                            *v = Value::String("uncertain".into());
                        }
                    }
                }
            }
            tx.execute(
                "UPDATE objects SET parts=?1 WHERE id=?2",
                params![value.to_string(), id],
            )?;
        }
        tx.commit()?;
        Ok(())
    }
}

fn canonical_path(path: &Path) -> std::io::Result<PathBuf> {
    match fs::canonicalize(path) {
        #[cfg(windows)]
        Ok(path) => {
            let text = path.to_string_lossy();
            Ok(PathBuf::from(text.strip_prefix("\\\\?\\").unwrap_or(&text)))
        }
        #[cfg(not(windows))]
        Ok(path) => Ok(path),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => {
            if fs::symlink_metadata(path).is_ok() {
                return Err(error);
            }
            let parent = path.parent().ok_or(error)?;
            Ok(canonical_path(parent)?.join(
                path.file_name()
                    .ok_or_else(|| std::io::Error::other("invalid data directory"))?,
            ))
        }
        Err(error) => Err(error),
    }
}

fn regular_if_present(path: &Path) -> std::io::Result<()> {
    match fs::symlink_metadata(path) {
        Ok(meta) if !meta.is_file() || meta.file_type().is_symlink() => {
            Err(std::io::Error::other(format!(
                "{} must be a regular file",
                path.file_name().unwrap_or_default().to_string_lossy()
            )))
        }
        Ok(_) => Ok(()),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(e) => Err(e),
    }
}

fn restrict(path: &Path, mode: u32) -> std::io::Result<()> {
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(path, fs::Permissions::from_mode(mode))?;
    }
    #[cfg(not(unix))]
    {
        let _ = (path, mode);
    }
    Ok(())
}

fn hexadecimal(value: &str, length: usize) -> bool {
    value.len() == length && value.bytes().all(|b| b.is_ascii_hexdigit())
}

fn setting_in(connection: &Connection, key: &str) -> Result<Option<String>> {
    Ok(connection
        .query_row("SELECT value FROM settings WHERE key=?1", [key], |r| {
            r.get(0)
        })
        .optional()?)
}

fn optional_lookup(connection: &Connection, path: &str) -> Result<Option<Node>> {
    match lookup_in(connection, path) {
        Ok(node) => Ok(Some(node)),
        Err(e) if e.status == StatusCode::NOT_FOUND => Ok(None),
        Err(e) => Err(e),
    }
}

fn lookup_in(connection: &Connection, path: &str) -> Result<Node> {
    let mut node = read_node(connection, 1, "/")?;
    if node.parent.is_some() || !node.entry.name.is_empty() || !node.entry.is_dir {
        return Err(Error::corrupt());
    }
    let mut walked = String::new();
    for segment in path.split('/').filter(|s| !s.is_empty()) {
        if !node.entry.is_dir {
            return Err(Error::conflict());
        }
        let id = connection
            .query_row(
                "SELECT id FROM entries WHERE parent=?1 AND name=?2 COLLATE BINARY",
                params![node.entry.id, segment],
                |r| r.get(0),
            )
            .optional()?
            .ok_or_else(Error::not_found)?;
        walked.push('/');
        walked.push_str(segment);
        node = read_node(connection, id, &walked)?;
    }
    Ok(node)
}

fn read_node(connection: &Connection, id: i64, path: &str) -> Result<Node> {
    let raw: (Option<i64>, String, i64, Option<i64>, i64, i64, i64, String) = connection.query_row("SELECT parent,name,dir,object,size,mtime,version,content_type FROM entries WHERE id=?1", [id], |r| Ok((r.get(0)?, r.get(1)?, r.get(2)?, r.get(3)?, r.get(4)?, r.get(5)?, r.get(6)?, r.get(7)?))).optional()?.ok_or_else(Error::not_found)?;
    if !(0..=1).contains(&raw.2)
        || raw.4 < 0
        || raw.6 < 1
        || (id != 1 && (raw.0.is_none() || !valid_name(&raw.1)))
    {
        return Err(Error::corrupt());
    }
    Ok(Node {
        parent: raw.0,
        object: raw.3,
        mtime: raw.5,
        entry: Entry {
            id,
            path: path.into(),
            name: raw.1,
            is_dir: raw.2 == 1,
            size: raw.4,
            mod_time: timestamp(raw.5)?,
            version: raw.6,
            content_type: raw.7,
            bucket: bucket_name(path).into(),
        },
    })
}

fn children_in(connection: &Connection, node: &Node) -> Result<Vec<Node>> {
    let raw = {
        let mut statement = connection
            .prepare("SELECT id,name FROM entries WHERE parent=?1 ORDER BY name COLLATE BINARY")?;
        statement
            .query_map([node.entry.id], |r| {
                Ok((r.get::<_, i64>(0)?, r.get::<_, String>(1)?))
            })?
            .collect::<std::result::Result<Vec<_>, _>>()?
    };
    raw.into_iter()
        .map(|(id, name)| {
            if !valid_name(&name) {
                return Err(Error::corrupt());
            }
            let path = format!("{}/{}", node.entry.path.trim_end_matches('/'), name);
            read_node(connection, id, &path)
        })
        .collect()
}

fn bucket_in(connection: &Connection, path: &str) -> Result<Bucket> {
    let name = bucket_name(path);
    if name.is_empty() {
        return Err(Error::invalid());
    }
    let node = lookup_in(connection, &format!("/{name}"))?;
    let (album, account, created): (String, String, i64) = connection
        .query_row(
            "SELECT album,account,created FROM buckets WHERE entry=?1",
            [node.entry.id],
            |r| Ok((r.get(0)?, r.get(1)?, r.get(2)?)),
        )
        .optional()?
        .ok_or_else(Error::corrupt)?;
    Ok(Bucket {
        id: node.entry.id,
        name: name.into(),
        album: Album {
            id: album,
            account_id: account,
        },
        created_at: timestamp(created)?,
    })
}

fn touch(connection: &Connection, parent: i64) -> Result<()> {
    connection.execute("WITH RECURSIVE ancestors(id) AS (SELECT id FROM entries WHERE id=?1 AND dir=1 UNION SELECT e.parent FROM entries e JOIN ancestors a ON e.id=a.id WHERE e.parent IS NOT NULL) UPDATE entries SET version=version+1,mtime=?2 WHERE dir=1 AND id IN (SELECT id FROM ancestors)", params![parent, now()])?;
    Ok(())
}

pub(crate) fn normalize_path(path: &str) -> Result<String> {
    if !path.starts_with('/') || path.contains('\\') || path.chars().any(char::is_control) {
        return Err(Error::invalid());
    }
    let mut segments = Vec::new();
    for segment in path.split('/') {
        match segment {
            "" | "." => {}
            ".." => return Err(Error::invalid()),
            value => segments.push(value),
        }
    }
    Ok(if segments.is_empty() {
        "/".into()
    } else {
        format!("/{}", segments.join("/"))
    })
}

pub(crate) fn valid_name(name: &str) -> bool {
    !name.is_empty()
        && name != "."
        && name != ".."
        && !name.contains(['/', '\\'])
        && !name.chars().any(char::is_control)
}

pub(crate) fn split_parent(path: &str) -> Result<(&str, &str)> {
    let (parent, name) = path.rsplit_once('/').ok_or_else(Error::invalid)?;
    if !valid_name(name) {
        return Err(Error::invalid());
    }
    Ok((if parent.is_empty() { "/" } else { parent }, name))
}

pub(crate) fn bucket_name(path: &str) -> &str {
    path.trim_start_matches('/').split('/').next().unwrap_or("")
}

fn parent_error(error: Error) -> Error {
    if error.status == StatusCode::NOT_FOUND {
        Error::conflict()
    } else {
        error
    }
}

pub(crate) fn check_conditions(node: Option<&Node>, headers: &HeaderMap) -> Result<()> {
    for (key, must_match) in [(header::IF_MATCH, true), (header::IF_NONE_MATCH, false)] {
        let mut values = headers.get_all(key).iter();
        if let Some(value) = values.next() {
            if values.next().is_some() {
                return Err(Error::invalid());
            }
            let value = value.to_str().map_err(|_| Error::invalid())?.trim();
            if value != "*"
                && (value.len() < 2
                    || !value.starts_with('"')
                    || !value.ends_with('"')
                    || value[1..value.len() - 1].contains(['"', ',']))
            {
                return Err(Error::invalid());
            }
            let matched = node.is_some_and(|n| value == "*" || value == n.entry.etag());
            if matched != must_match {
                return Err(Error::new(
                    StatusCode::PRECONDITION_FAILED,
                    "precondition_failed",
                ));
            }
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use rusqlite::params;

    #[test]
    fn normalizes_paths_like_go() {
        assert_eq!(normalize_path("/a//./b/").unwrap(), "/a/b");
        assert_eq!(normalize_path("////").unwrap(), "/");
        assert!(normalize_path("a/b").is_err());
        assert!(normalize_path("/a/../b").is_err());
        assert!(normalize_path("/a\\b").is_err());
    }

    #[test]
    fn recovery_marks_interrupted_jobs_without_replaying_remote_work() {
        let directory = tempfile::tempdir().unwrap();
        let store = Storage::open(directory.path().to_path_buf()).unwrap();
        {
            let connection = store.connection.lock().unwrap();
            connection.execute(
                "INSERT INTO jobs(id,kind,path,state,created,updated) VALUES(?1,?2,?3,?4,?5,?6)",
                params!["receiving-job", "write", "/receiving", "receiving", 0, 0],
            ).unwrap();
            connection.execute(
                "INSERT INTO jobs(id,kind,path,state,created,updated) VALUES(?1,?2,?3,?4,?5,?6)",
                params!["uploading-job", "write", "/uploading", "uploading", 0, 0],
            ).unwrap();
        }
        store.recover().unwrap();
        let connection = store.connection.lock().unwrap();
        let receiving: String = connection
            .query_row(
                "SELECT state FROM jobs WHERE id='receiving-job'",
                [],
                |row| row.get(0),
            )
            .unwrap();
        let uploading: String = connection
            .query_row(
                "SELECT state FROM jobs WHERE id='uploading-job'",
                [],
                |row| row.get(0),
            )
            .unwrap();
        assert_eq!(receiving, "aborted");
        assert_eq!(uploading, "uncertain");
    }
}
