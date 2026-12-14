use crate::error::{Error, Result};
use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;

#[derive(Clone, Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Entry {
    pub(crate) id: i64,
    pub(crate) path: String,
    pub(crate) name: String,
    pub(crate) is_dir: bool,
    pub(crate) size: i64,
    pub(crate) mod_time: DateTime<Utc>,
    pub(crate) version: i64,
    pub(crate) content_type: String,
    pub(crate) bucket: String,
}

impl Entry {
    pub(crate) fn etag(&self) -> String {
        format!("\"{}-{}\"", self.id, self.version)
    }
}

#[derive(Clone)]
pub(crate) struct Node {
    pub(crate) entry: Entry,
    pub(crate) parent: Option<i64>,
    pub(crate) object: Option<i64>,
    pub(crate) mtime: i64,
}

#[derive(Serialize)]
pub(crate) struct Listing {
    pub(crate) entry: Entry,
    pub(crate) entries: Vec<Entry>,
}

#[derive(Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct RemoteObject {
    pub(crate) id: String,
    #[serde(rename = "accountID")]
    pub(crate) account_id: String,
    #[serde(default)]
    pub(crate) dedup_key: String,
    #[serde(default)]
    pub(crate) sha1: String,
    pub(crate) size: i64,
}

#[derive(Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Carrier {
    pub(crate) format: String,
    #[serde(default)]
    pub(crate) sha1: String,
    pub(crate) size: i64,
    pub(crate) payload_offset: i64,
    pub(crate) payload_size: i64,
}

#[derive(Clone, Serialize, Deserialize)]
pub(crate) struct PartPlan {
    pub(crate) index: usize,
    pub(crate) offset: i64,
    pub(crate) length: i64,
    pub(crate) kind: String,
    pub(crate) budget: i64,
}

#[derive(Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct ObjectPart {
    pub(crate) plan: PartPlan,
    pub(crate) carrier: Carrier,
    pub(crate) remote: RemoteObject,
    pub(crate) upload_state: String,
    #[serde(default)]
    pub(crate) album_state: String,
    #[serde(default)]
    pub(crate) trash_state: String,
}

#[derive(Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct UploadPolicy {
    pub(crate) format: String,
    pub(crate) part_size: i64,
}

#[derive(Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Manifest {
    pub(crate) version: i64,
    pub(crate) logical_size: i64,
    pub(crate) policy: UploadPolicy,
    pub(crate) parts: Vec<ObjectPart>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub(crate) album_states: BTreeMap<String, Vec<String>>,
}

impl Manifest {
    pub(crate) fn validate_read(&self, account: &str) -> Result<()> {
        if self.version != 1
            || self.logical_size < 0
            || self.parts.is_empty()
            || !matches!(self.policy.format.as_str(), "bmp" | "mp4")
            || self.policy.part_size <= 0
        {
            return Err(Error::corrupt());
        }
        let mut offset = 0;
        for (index, part) in self.parts.iter().enumerate() {
            let p = &part.plan;
            let c = &part.carrier;
            let r = &part.remote;
            if p.index != index
                || p.offset != offset
                || p.length < 0
                || p.length > self.logical_size - offset
                || (p.length == 0 && (self.logical_size != 0 || self.parts.len() != 1))
                || p.budget <= 0
                || !matches!(p.kind.as_str(), "bmp" | "mp4")
                || c.format.is_empty()
                || c.size < 0
                || c.size > p.budget
                || c.payload_offset < 0
                || c.payload_offset > c.size
                || c.payload_size != p.length
                || c.payload_size > c.size - c.payload_offset
                || c.size - c.payload_size > 1 << 20
                || !reference(&r.id)
                || r.account_id != account
                || r.size != c.size
                || (!c.sha1.is_empty()
                    && !r.sha1.is_empty()
                    && !c.sha1.eq_ignore_ascii_case(&r.sha1))
                || !matches!(
                    part.upload_state.as_str(),
                    "queued" | "packing" | "sealed" | "uploading" | "uncertain" | "confirmed"
                )
                || !matches!(
                    part.album_state.as_str(),
                    "" | "attached" | "attaching" | "uncertain"
                )
            {
                return Err(Error::corrupt());
            }
            if part.upload_state != "confirmed" || !part.trash_state.is_empty() {
                return Err(Error::new(
                    axum::http::StatusCode::SERVICE_UNAVAILABLE,
                    "object_busy",
                ));
            }
            offset += p.length;
        }
        if offset != self.logical_size {
            return Err(Error::corrupt());
        }
        for (album, states) in &self.album_states {
            if !reference(album)
                || states.len() != self.parts.len()
                || states
                    .iter()
                    .any(|v| !matches!(v.as_str(), "" | "attached" | "attaching" | "uncertain"))
            {
                return Err(Error::corrupt());
            }
        }
        Ok(())
    }

    pub(crate) fn carrier_kind(&self) -> &str {
        let kind = self
            .parts
            .first()
            .map(|p| p.plan.kind.as_str())
            .unwrap_or("");
        if matches!(kind, "bmp" | "mp4") && self.parts.iter().all(|p| p.plan.kind == kind) {
            kind
        } else {
            ""
        }
    }
}

#[derive(Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Bucket {
    pub(crate) id: i64,
    pub(crate) name: String,
    pub(crate) album: Album,
    pub(crate) created_at: DateTime<Utc>,
}

#[derive(Clone, Serialize)]
pub(crate) struct Album {
    pub(crate) id: String,
    #[serde(rename = "accountID")]
    pub(crate) account_id: String,
}

#[derive(Serialize)]
pub(crate) struct AccountView {
    pub(crate) id: String,
    pub(crate) email: String,
    pub(crate) selected: bool,
}

#[derive(Clone)]
pub(crate) struct Credential {
    pub(crate) id: String,
    pub(crate) email: String,
    pub(crate) android_id: String,
    pub(crate) master_token: String,
}

#[derive(Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub(crate) struct UploadSettings {
    pub(crate) large_file_format: String,
    pub(crate) mp4_part_size: i64,
    pub(crate) bmp_part_size: i64,
}

impl Default for UploadSettings {
    fn default() -> Self {
        Self {
            large_file_format: "bmp".into(),
            mp4_part_size: 6_000_000_000,
            bmp_part_size: 150_000_000,
        }
    }
}

impl UploadSettings {
    pub(crate) fn validate(&self) -> Result<()> {
        if !matches!(self.large_file_format.as_str(), "mp4" | "bmp")
            || !(1_000_000_000..=9_000_000_000).contains(&self.mp4_part_size)
            || !(100_000_000..=150_000_000).contains(&self.bmp_part_size)
        {
            return Err(Error::invalid());
        }
        Ok(())
    }
}

pub(crate) fn reference(value: &str) -> bool {
    !value.is_empty() && value.len() <= 8192 && !value.chars().any(|c| c <= ' ' || c == '\u{7f}')
}

pub(crate) fn timestamp(nanos: i64) -> Result<DateTime<Utc>> {
    DateTime::from_timestamp(
        nanos.div_euclid(1_000_000_000),
        nanos.rem_euclid(1_000_000_000) as u32,
    )
    .ok_or_else(Error::corrupt)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeMap;

    fn valid_manifest() -> Manifest {
        Manifest {
            version: 1,
            logical_size: 4,
            policy: UploadPolicy {
                format: "bmp".into(),
                part_size: 150_000_000,
            },
            parts: vec![ObjectPart {
                plan: PartPlan {
                    index: 0,
                    offset: 0,
                    length: 4,
                    kind: "bmp".into(),
                    budget: 150_000_000,
                },
                carrier: Carrier {
                    format: "guludrive-bmp-v2".into(),
                    sha1: String::new(),
                    size: 100,
                    payload_offset: 86,
                    payload_size: 4,
                },
                remote: RemoteObject {
                    id: "remote".into(),
                    account_id: "account".into(),
                    dedup_key: String::new(),
                    sha1: String::new(),
                    size: 100,
                },
                upload_state: "confirmed".into(),
                album_state: "attached".into(),
                trash_state: String::new(),
            }],
            album_states: BTreeMap::new(),
        }
    }

    #[test]
    fn accepts_a_complete_read_manifest() {
        assert!(valid_manifest().validate_read("account").is_ok());
    }

    #[test]
    fn rejects_carrier_padding_overhead() {
        let mut manifest = valid_manifest();
        manifest.parts[0].carrier.size = manifest.parts[0].carrier.payload_size + (1 << 20) + 1;
        manifest.parts[0].remote.size = manifest.parts[0].carrier.size;
        assert!(manifest.validate_read("account").is_err());
    }
}

pub(crate) fn now() -> i64 {
    Utc::now()
        .timestamp_nanos_opt()
        .expect("current time fits SQLite nanoseconds")
}
