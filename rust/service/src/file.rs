use axum::{
    body::Body,
    http::{HeaderMap, HeaderValue, Method, StatusCode, header},
    response::{IntoResponse, Response},
};
use bytes::Bytes;
use futures_util::{StreamExt, stream};
use std::{io, sync::Arc, time::SystemTime};

use crate::{
    AppState,
    auth::single_header,
    error::{Error, Result},
    google::Google,
    model::{Entry, Manifest, RemoteObject},
};

const DATA_CSP: &str = "sandbox; default-src 'none'; base-uri 'none'; form-action 'none'";

type Segment = (RemoteObject, i64, i64);

// The response owns the upstream stream. Dropping a cancelled response drops
// its current Google connection; no detached download task survives the client.
struct Reader {
    google: Arc<Google>,
    segments: std::vec::IntoIter<Segment>,
    upstream: Option<reqwest::Response>,
    remaining: i64,
}

impl Reader {
    async fn next(&mut self) -> Result<Option<Bytes>> {
        loop {
            if self.remaining == 0 {
                self.upstream.take();
                let Some((object, offset, length)) = self.segments.next() else {
                    return Ok(None);
                };
                self.upstream = Some(self.google.open_range(&object, offset, length).await?);
                self.remaining = length;
            }
            let response = self.upstream.as_mut().ok_or_else(Error::remote)?;
            let chunk = response
                .chunk()
                .await
                .map_err(|_| Error::remote())?
                .ok_or_else(|| Error::new(StatusCode::BAD_GATEWAY, "unexpected_eof"))?;
            if chunk.is_empty() {
                continue;
            }
            if chunk.len() as i64 > self.remaining {
                return Err(Error::new(StatusCode::BAD_GATEWAY, "remote_range_mismatch"));
            }
            let count = chunk.len();
            self.remaining -= count as i64;
            return Ok(Some(chunk.slice(..count)));
        }
    }
}

pub(crate) async fn response(
    state: &AppState,
    path: &str,
    method: Method,
    headers: HeaderMap,
    inline: bool,
) -> Response {
    match prepare(state, path, method, &headers, inline).await {
        Ok(response) => response,
        Err(error) => error.into_response(),
    }
}

async fn prepare(
    state: &AppState,
    path: &str,
    method: Method,
    headers: &HeaderMap,
    inline: bool,
) -> Result<Response> {
    let node = state.store.lookup(path)?;
    let entry = &node.entry;
    if entry.is_dir {
        return Err(Error::new(StatusCode::METHOD_NOT_ALLOWED, "is_directory"));
    }
    let manifest = state.store.manifest(&node)?;
    let kind = manifest.carrier_kind();
    if let Some(status) = preconditions(headers, entry)? {
        let mut response = status.into_response();
        response.headers_mut().insert(
            header::ETAG,
            HeaderValue::from_str(&entry.etag()).map_err(|_| Error::corrupt())?,
        );
        return Ok(response);
    }
    let range = if kind == "mp4" || method == Method::HEAD {
        None
    } else {
        match requested_range(headers, entry) {
            Ok(range) => range,
            Err(error) if error.status == StatusCode::RANGE_NOT_SATISFIABLE => {
                let mut response = error.into_response();
                response.headers_mut().insert(
                    header::CONTENT_RANGE,
                    HeaderValue::from_str(&format!("bytes */{}", entry.size))
                        .map_err(|_| Error::corrupt())?,
                );
                return Ok(response);
            }
            Err(error) => return Err(error),
        }
    };
    let (start, end) = range.unwrap_or((0, entry.size));
    let length = end - start;
    let mut response = Response::new(Body::empty());
    *response.status_mut() = if range.is_some() {
        StatusCode::PARTIAL_CONTENT
    } else {
        StatusCode::OK
    };
    set_headers(&mut response, entry, length, kind, range, inline)?;
    if method == Method::HEAD || length == 0 {
        return Ok(response);
    }
    let mut reader = Reader {
        google: Arc::clone(&state.google),
        segments: segments(&manifest, start, end)?.into_iter(),
        upstream: None,
        remaining: 0,
    };
    // Read one bounded upstream chunk before committing successful file headers.
    // An opening failure is still a JSON 5xx; later failures truncate the stream.
    let first = reader.next().await?.ok_or_else(Error::remote)?;
    let tail = stream::try_unfold(reader, |mut reader| async move {
        match reader.next().await {
            Ok(Some(bytes)) => Ok(Some((bytes, reader))),
            Ok(None) => Ok(None),
            Err(error) => Err(io::Error::other(error.code)),
        }
    });
    let body = stream::once(async move { Ok::<Bytes, io::Error>(first) }).chain(tail);
    *response.body_mut() = Body::from_stream(body);
    Ok(response)
}

fn preconditions(headers: &HeaderMap, entry: &Entry) -> Result<Option<StatusCode>> {
    let etag = entry.etag();
    if let Some(value) = single_header(headers, "if-match")? {
        if !etag_matches(value, &etag, false)? {
            return Ok(Some(StatusCode::PRECONDITION_FAILED));
        }
    } else if let Some(value) = single_header(headers, "if-unmodified-since")? {
        if let Ok(date) = httpdate::parse_http_date(value) {
            if entry.mod_time.timestamp() > unix_seconds(date) {
                return Ok(Some(StatusCode::PRECONDITION_FAILED));
            }
        }
    }
    if let Some(value) = single_header(headers, "if-none-match")? {
        if etag_matches(value, &etag, true)? {
            return Ok(Some(StatusCode::NOT_MODIFIED));
        }
    } else if let Some(value) = single_header(headers, "if-modified-since")? {
        if let Ok(date) = httpdate::parse_http_date(value) {
            if entry.mod_time.timestamp() <= unix_seconds(date) {
                return Ok(Some(StatusCode::NOT_MODIFIED));
            }
        }
    }
    Ok(None)
}

fn etag_matches(value: &str, etag: &str, weak: bool) -> Result<bool> {
    if value.trim() == "*" {
        return Ok(true);
    }
    let mut matched = false;
    for token in value.split(',') {
        let token = token.trim();
        let candidate = if weak {
            token.strip_prefix("W/").unwrap_or(token)
        } else {
            token
        };
        let quoted = candidate.strip_prefix("W/").unwrap_or(candidate);
        if quoted.len() < 2 || !quoted.starts_with('"') || !quoted.ends_with('"') {
            return Err(Error::invalid());
        }
        matched |= candidate == etag;
    }
    Ok(matched)
}

fn requested_range(headers: &HeaderMap, entry: &Entry) -> Result<Option<(i64, i64)>> {
    let Some(value) = single_header(headers, "range")? else {
        return Ok(None);
    };
    if let Some(value) = single_header(headers, "if-range")? {
        let current = if value.starts_with('"') {
            value == entry.etag()
        } else {
            httpdate::parse_http_date(value)
                .is_ok_and(|date| unix_seconds(date) == entry.mod_time.timestamp())
        };
        if !current {
            return Ok(None);
        }
    }
    let invalid = || Error::new(StatusCode::RANGE_NOT_SATISFIABLE, "range_not_satisfiable");
    let total = entry.size;
    let value = value.strip_prefix("bytes=").ok_or_else(invalid)?;
    if total <= 0 || value.contains(',') {
        return Err(invalid());
    }
    let (left, right) = value.split_once('-').ok_or_else(invalid)?;
    if left.is_empty() {
        let suffix: i64 = right.parse().map_err(|_| invalid())?;
        if suffix <= 0 {
            return Err(invalid());
        }
        return Ok(Some((total.saturating_sub(suffix).max(0), total)));
    }
    let start: i64 = left.parse().map_err(|_| invalid())?;
    let last = if right.is_empty() {
        total - 1
    } else {
        right.parse::<i64>().map_err(|_| invalid())?.min(total - 1)
    };
    if start < 0 || start >= total || last < start {
        return Err(invalid());
    }
    Ok(Some((start, last + 1)))
}

fn segments(manifest: &Manifest, start: i64, end: i64) -> Result<Vec<Segment>> {
    let mut result = Vec::new();
    let mut covered = 0;
    for part in &manifest.parts {
        let from = start.max(part.plan.offset);
        let to = end.min(part.plan.offset + part.plan.length);
        if from >= to {
            continue;
        }
        let length = to - from;
        result.push((
            part.remote.clone(),
            part.carrier.payload_offset + from - part.plan.offset,
            length,
        ));
        covered += length;
    }
    if covered != end - start {
        return Err(Error::corrupt());
    }
    Ok(result)
}

fn set_headers(
    response: &mut Response,
    entry: &Entry,
    length: i64,
    kind: &str,
    range: Option<(i64, i64)>,
    inline: bool,
) -> Result<()> {
    let headers = response.headers_mut();
    headers.insert(
        header::CONTENT_LENGTH,
        HeaderValue::from_str(&length.to_string()).map_err(|_| Error::corrupt())?,
    );
    headers.insert(
        header::ETAG,
        HeaderValue::from_str(&entry.etag()).map_err(|_| Error::corrupt())?,
    );
    let content_type = if entry.content_type.is_empty() {
        "application/octet-stream"
    } else {
        &entry.content_type
    };
    headers.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_str(content_type).map_err(|_| Error::corrupt())?,
    );
    headers.insert(
        header::ACCEPT_RANGES,
        HeaderValue::from_static(if kind == "mp4" { "none" } else { "bytes" }),
    );
    let disposition = if inline { "inline" } else { "attachment" };
    let filename =
        percent_encoding::utf8_percent_encode(&entry.name, percent_encoding::NON_ALPHANUMERIC);
    headers.insert(
        header::CONTENT_DISPOSITION,
        HeaderValue::from_str(&format!("{disposition}; filename*=UTF-8''{filename}"))
            .map_err(|_| Error::corrupt())?,
    );
    headers.insert(
        header::CONTENT_SECURITY_POLICY,
        HeaderValue::from_static(DATA_CSP),
    );
    let date: SystemTime = entry.mod_time.into();
    headers.insert(
        header::LAST_MODIFIED,
        HeaderValue::from_str(&httpdate::fmt_http_date(date)).map_err(|_| Error::corrupt())?,
    );
    if let Some((start, end)) = range {
        headers.insert(
            header::CONTENT_RANGE,
            HeaderValue::from_str(&format!("bytes {start}-{}/{}", end - 1, entry.size))
                .map_err(|_| Error::corrupt())?,
        );
    }
    Ok(())
}

fn unix_seconds(date: SystemTime) -> i64 {
    date.duration_since(SystemTime::UNIX_EPOCH)
        .map(|value| value.as_secs() as i64)
        .unwrap_or(-1)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeMap;

    fn part(
        index: usize,
        offset: i64,
        length: i64,
        payload_offset: i64,
        id: &str,
    ) -> crate::model::ObjectPart {
        crate::model::ObjectPart {
            plan: crate::model::PartPlan {
                index,
                offset,
                length,
                kind: "bmp".into(),
                budget: 150_000_000,
            },
            carrier: crate::model::Carrier {
                format: "guludrive-bmp-v2".into(),
                sha1: String::new(),
                size: payload_offset + length,
                payload_offset,
                payload_size: length,
            },
            remote: RemoteObject {
                id: id.into(),
                account_id: "account".into(),
                dedup_key: String::new(),
                sha1: String::new(),
                size: payload_offset + length,
            },
            upload_state: "confirmed".into(),
            album_state: "attached".into(),
            trash_state: String::new(),
        }
    }

    #[test]
    fn maps_a_logical_range_across_carriers() {
        let manifest = Manifest {
            version: 1,
            logical_size: 7,
            policy: crate::model::UploadPolicy {
                format: "bmp".into(),
                part_size: 150_000_000,
            },
            parts: vec![part(0, 0, 4, 86, "first"), part(1, 4, 3, 120, "second")],
            album_states: BTreeMap::new(),
        };
        let result = segments(&manifest, 2, 6).unwrap();
        assert_eq!(result.len(), 2);
        assert_eq!((result[0].1, result[0].2), (88, 2));
        assert_eq!((result[1].1, result[1].2), (120, 2));
    }
}
