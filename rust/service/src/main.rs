mod auth;
mod error;
mod google;
mod model;
mod storage;
mod wire;

use axum::{
    body::Body,
    extract::{Path, Query, State},
    http::{header, HeaderMap, HeaderValue, Method, StatusCode},
    response::{IntoResponse, Response},
    routing::{any, get},
    Router,
};
use futures_util::StreamExt;
use reqwest::Response as RemoteResponse;
use serde::{de::DeserializeOwned, Deserialize, Serialize};
use sha1::{Digest, Sha1};
use std::{
    collections::HashMap,
    env,
    path::{Path as FsPath, PathBuf},
    sync::Arc,
    time::{Duration, SystemTime},
};
use tokio::{
    fs,
    io::{AsyncReadExt, AsyncSeekExt, AsyncWriteExt},
    net::TcpListener,
    sync::mpsc,
};
use tokio_stream::wrappers::ReceiverStream;
use tower_http::trace::TraceLayer;
use url::Url;

use crate::{
    auth::{origin_gate, random_id},
    error::{Error, Result},
    google::Google,
    model::{Carrier, Entry, Manifest, ObjectPart, PartPlan, RemoteObject, UploadPolicy},
    storage::{normalize_path, Storage},
};

const MAX_JSON: usize = 64 << 10;
const BMP_HEADER_SIZE: i64 = 54;
const BMP_METADATA_SIZE: i64 = 32;
const BMP_PAYLOAD_OFFSET: i64 = BMP_HEADER_SIZE + BMP_METADATA_SIZE;
const BMP_ROW_STRIDE: i64 = 1024 * 3;
const MAX_BMP_CARRIER_SIZE: i64 = 150_000_000;
const MAX_BMP_PAYLOAD_SIZE: i64 = (MAX_BMP_CARRIER_SIZE - BMP_HEADER_SIZE) / BMP_ROW_STRIDE * BMP_ROW_STRIDE - BMP_METADATA_SIZE;

#[derive(Clone)]
struct AppState {
    store: Arc<Storage>,
    security: Arc<auth::Security>,
    google: Arc<Google>,
    public_origin: Option<String>,
    ready_token: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct SetupInput {
    username: String,
    #[serde(rename = "password")]
    password: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct AdminInput {
    #[serde(rename = "currentPassword")]
    current_password: String,
    username: Option<String>,
    #[serde(rename = "password")]
    password: Option<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PathInput {
    path: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct BucketInput {
    name: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct TransferInput {
    source: String,
    destination: String,
    #[serde(default)]
    overwrite: bool,
    #[serde(default)]
    recursive: bool,
}

#[derive(Serialize)]
struct GDirectView {
    enabled: bool,
    ip: &'static str,
    selecting: bool,
}

#[derive(Serialize)]
struct StatusView {
    version: &'static str,
    service: &'static str,
    dav: &'static str,
    #[serde(rename = "googleReady")]
    google_ready: bool,
    gdirect: GDirectView,
    #[serde(rename = "readyToken", skip_serializing_if = "Option::is_none")]
    ready_token: Option<String>,
}

fn json<T: Serialize>(status: StatusCode, value: &T) -> Response {
    match serde_json::to_vec(value) {
        Ok(body) => (
            status,
            [(header::CONTENT_TYPE, "application/json; charset=utf-8")],
            body,
        )
            .into_response(),
        Err(_) => Error::database().into_response(),
    }
}

fn error(err: Error) -> Response { err.into_response() }

async fn limited_body(mut body: Body, limit: usize) -> Result<Vec<u8>> {
    let mut result = Vec::new();
    let mut stream = body.into_data_stream();
    while let Some(chunk) = stream.next().await {
        let chunk = chunk.map_err(|_| Error::invalid())?;
        if chunk.len() > limit.saturating_sub(result.len()) {
            return Err(Error::new(StatusCode::PAYLOAD_TOO_LARGE, "request_too_large"));
        }
        result.extend_from_slice(&chunk);
    }
    Ok(result)
}

async fn json_body<T: DeserializeOwned>(body: Body) -> Result<T> {
    let bytes = limited_body(body, MAX_JSON).await?;
    serde_json::from_slice(&bytes).map_err(|_| Error::invalid())
}

fn json_content_type(headers: &HeaderMap) -> Result<()> {
    let value = headers
        .get(header::CONTENT_TYPE)
        .and_then(|value| value.to_str().ok())
        .ok_or_else(|| Error::new(StatusCode::UNSUPPORTED_MEDIA_TYPE, "json_content_type_required"))?;
    if value.split(';').next().map(str::trim) != Some("application/json") {
        return Err(Error::new(StatusCode::UNSUPPORTED_MEDIA_TYPE, "json_content_type_required"));
    }
    Ok(())
}

fn secure_request(state: &AppState, headers: &HeaderMap, method: &Method) -> Result<bool> {
    let secure = origin_gate(headers, state.public_origin.as_deref(), method, true)?;
    state.security.session(headers)?;
    Ok(secure)
}

async fn status(State(state): State<Arc<AppState>>, headers: HeaderMap) -> Response {
    if headers.get(header::HOST).is_none() {
        return error(Error::invalid());
    }
    let ready_probe = !state.ready_token.is_empty()
        && headers.get("x-guludrive-ready").and_then(|value| value.to_str().ok()) == Some(state.ready_token.as_str());
    if !ready_probe {
        if let Err(err) = state.security.session(&headers) {
            return error(err);
        }
    }
    let ready = state.store.accounts().map(|accounts| accounts.iter().any(|account| account.selected)).unwrap_or(false);
    json(
        StatusCode::OK,
        &StatusView {
            version: "rust-service-0.5.0",
            service: "rust",
            dav: "ready",
            google_ready: ready,
            gdirect: GDirectView { enabled: false, ip: "", selecting: false },
            ready_token: ready_probe.then(|| state.ready_token.clone()),
        },
    )
}

async fn api_root(State(state): State<Arc<AppState>>, method: Method, headers: HeaderMap) -> Response {
    if method == Method::GET { return status(State(state), headers).await; }
    error(Error::not_found())
}

async fn api_dispatch(
    State(state): State<Arc<AppState>>,
    Path(raw_path): Path<String>,
    method: Method,
    headers: HeaderMap,
    Query(query): Query<HashMap<String, String>>,
    body: Body,
) -> Response {
    let path = raw_path.trim_start_matches('/');
    match (path, method.clone()) {
        ("setup", Method::GET) => {
            if let Err(err) = origin_gate(&headers, state.public_origin.as_deref(), &method, true) { return error(err); }
            return match state.security.initialized() { Ok(initialized) => json(StatusCode::OK, &serde_json::json!({"initialized": initialized})), Err(err) => error(err) };
        }
        ("setup", Method::POST) => {
            if let Err(err) = origin_gate(&headers, state.public_origin.as_deref(), &method, true) { return error(err); }
            if let Err(err) = json_content_type(&headers) { return error(err); }
            let input: SetupInput = match json_body(body).await { Ok(value) => value, Err(err) => return error(err) };
            return match state.security.setup(&state.store, input.username, input.password).await {
                Ok(()) => json(StatusCode::OK, &serde_json::json!({"initialized": true})),
                Err(err) => error(err),
            };
        }
        ("session", Method::POST) => {
            let secure = match origin_gate(&headers, state.public_origin.as_deref(), &method, true) { Ok(secure) => secure, Err(err) => return error(err) };
            if let Err(err) = json_content_type(&headers) { return error(err); }
            let input: SetupInput = match json_body(body).await { Ok(value) => value, Err(err) => return error(err) };
            return match state.security.login(input.username, input.password, secure).await {
                Ok(cookie) => {
                    let mut response = json(StatusCode::OK, &serde_json::json!({"username": state.security.username().unwrap_or_default()}));
                    response.headers_mut().insert(header::SET_COOKIE, cookie);
                    response
                }
                Err(err) => error(err),
            };
        }
        ("session", Method::DELETE) => {
            let secure = match origin_gate(&headers, state.public_origin.as_deref(), &method, true) { Ok(secure) => secure, Err(err) => return error(err) };
            return match state.security.logout(&headers, secure) { Ok(cookie) => { let mut response = StatusCode::NO_CONTENT.into_response(); response.headers_mut().insert(header::SET_COOKIE, cookie); response }, Err(err) => error(err) };
        }
        _ => {}
    }

    let secure = match secure_request(&state, &headers, &method) { Ok(secure) => secure, Err(err) => return error(err) };
    let _ = secure;

    match (path, method) {
        ("admin", Method::GET) => match state.security.username() { Ok(username) => json(StatusCode::OK, &serde_json::json!({"username": username})), Err(err) => error(err) },
        ("admin", Method::PATCH) => {
            if let Err(err) = json_content_type(&headers) { return error(err); }
            let input: AdminInput = match json_body(body).await { Ok(value) => value, Err(err) => return error(err) };
            match state.security.change(&state.store, input.current_password, input.username, input.password).await {
                Ok(username) => json(StatusCode::OK, &serde_json::json!({"username": username})),
                Err(err) => error(err),
            }
        }
        ("status", Method::GET) => status(State(state), headers).await,
        ("accounts", Method::GET) => match state.store.accounts() { Ok(accounts) => json(StatusCode::OK, &serde_json::json!({"accounts": accounts})), Err(err) => error(err) },
        ("accounts/google", Method::POST) => error(Error::unsupported("google_login_not_supported")),
        (value, Method::POST) if value.starts_with("accounts/") && value.ends_with("/select") => {
            let id = value.trim_start_matches("accounts/").trim_end_matches("/select");
            match state.store.select_account(id) { Ok(()) => json(StatusCode::OK, &serde_json::json!({"ok": true})), Err(err) => error(err) }
        }
        (value, Method::DELETE) if value.starts_with("accounts/") => {
            let id = value.trim_start_matches("accounts/");
            match state.store.remove_account(id) { Ok(()) => json(StatusCode::OK, &serde_json::json!({"ok": true})), Err(err) => error(err) }
        }
        ("buckets", Method::GET) => match state.store.buckets() { Ok(buckets) => json(StatusCode::OK, &serde_json::json!({"buckets": buckets})), Err(err) => error(err) },
        ("buckets", Method::POST) => {
            if let Err(err) = json_content_type(&headers) { return error(err); }
            let input: BucketInput = match json_body(body).await { Ok(value) => value, Err(err) => return error(err) };
            let path = format!("/{}", input.name);
            match state.store.mkdir(&path) { Ok(entry) => { let mut response = json(StatusCode::CREATED, &serde_json::json!({"entry": entry})); response.headers_mut().insert(header::ETAG, HeaderValue::from_str(&entry.etag()).unwrap()); response }, Err(err) => error(err) }
        }
        ("directories", Method::POST) => {
            if let Err(err) = json_content_type(&headers) { return error(err); }
            let input: PathInput = match json_body(body).await { Ok(value) => value, Err(err) => return error(err) };
            let path = match normalize_path(&input.path) { Ok(path) if path != "/" => path, Ok(_) => return error(Error::invalid()), Err(err) => return error(err) };
            match state.store.mkdir(&path) { Ok(entry) => { let mut response = json(StatusCode::CREATED, &serde_json::json!({"entry": entry})); response.headers_mut().insert(header::ETAG, HeaderValue::from_str(&entry.etag()).unwrap()); response }, Err(err) => error(err) }
        }
        ("files", Method::GET) => {
            let path = match query_path(&query) { Ok(path) => path, Err(err) => return error(err) };
            match state.store.list(&path) { Ok(listing) => json(StatusCode::OK, &listing), Err(err) => error(err) }
        }
        ("files", Method::PUT) => {
            let path = match query_path(&query) { Ok(path) => path, Err(err) => return error(err) };
            match upload_file(&state, &path, &headers, body).await { Ok((entry, _)) => { let mut response = json(StatusCode::CREATED, &serde_json::json!({"entry": entry})); response.headers_mut().insert(header::ETAG, HeaderValue::from_str(&entry.etag()).unwrap()); response }, Err(err) => error(err) }
        }
        ("files", Method::DELETE) => {
            let path = match query_path(&query) { Ok(path) => path, Err(err) => return error(err) };
            match state.store.remove(&path, &headers) { Ok(()) => json(StatusCode::OK, &serde_json::json!({"ok": true})), Err(err) => error(err) }
        }
        ("file", Method::GET) | ("file", Method::HEAD) => {
            let path = match query_path(&query) { Ok(path) => path, Err(err) => return error(err) };
            file_response(&state, &path, method, headers).await
        }
        ("copy", Method::POST) | ("move", Method::POST) => {
            if let Err(err) = json_content_type(&headers) { return error(err); }
            let input: TransferInput = match json_body(body).await { Ok(value) => value, Err(err) => return error(err) };
            let source = match normalize_path(&input.source) { Ok(path) => path, Err(err) => return error(err) };
            let destination = match normalize_path(&input.destination) { Ok(path) => path, Err(err) => return error(err) };
            match state.store.transfer(&source, &destination, path == "move", input.overwrite, input.recursive, &headers) { Ok((entry, created)) => { let status = if created { StatusCode::CREATED } else { StatusCode::NO_CONTENT }; json(status, &serde_json::json!({"entry": entry})) }, Err(err) => error(err) }
        }
        ("upload-settings", Method::GET) => match state.store.upload_settings() { Ok(settings) => json(StatusCode::OK, &settings), Err(err) => error(err) },
        ("upload-settings", Method::PUT) => {
            if let Err(err) = json_content_type(&headers) { return error(err); }
            let settings: model::UploadSettings = match json_body(body).await { Ok(value) => value, Err(err) => return error(err) };
            if let Err(err) = settings.validate() { return error(err); }
            let values = [("upload.large_file_format", settings.large_file_format.as_str()), ("upload.mp4_part_size", &settings.mp4_part_size.to_string()), ("upload.bmp_part_size", &settings.bmp_part_size.to_string())];
            match state.store.save_settings(&values) { Ok(()) => json(StatusCode::OK, &settings), Err(err) => error(err) }
        }
        ("download-settings", Method::GET) | ("download-settings", Method::PUT) => error(Error::unsupported("download_settings_not_implemented")),
        ("download-links", Method::POST) => error(Error::unsupported("download_links_not_implemented")),
        ("proxy-script", Method::POST) => error(Error::unsupported("worker_proxy_not_supported")),
        ("gdirect/refresh", Method::POST) => error(Error::unsupported("gdirect_not_supported")),
        _ => error(Error::not_found()),
    }
}

fn query_path(query: &HashMap<String, String>) -> Result<String> {
    let value = query.get("path").ok_or_else(Error::invalid)?;
    normalize_path(value)
}

async fn dav(
    State(state): State<Arc<AppState>>,
    method: Method,
    headers: HeaderMap,
    Path(raw_path): Path<String>,
    body: Body,
) -> Response {
    if let Err(err) = origin_gate(&headers, state.public_origin.as_deref(), &method, false) { return error(err); }
    if let Err(err) = state.security.basic(&headers).await { return error(err); }
    if headers.get_all("if").iter().next().is_some() { return error(Error::unsupported("dav_if_header")); }
    if method == Method::OPTIONS {
        return (StatusCode::OK, [("DAV", "1, 3"), ("Allow", "OPTIONS, GET, HEAD, PUT, DELETE, PROPFIND, MKCOL, COPY, MOVE")]).into_response();
    }
    let path = match dav_path(&raw_path) { Ok(path) => path, Err(err) => return error(err) };
    match method.as_str() {
        "GET" | "HEAD" => file_response(&state, &path, method, headers).await,
        "PROPFIND" => propfind(&state, &path, &headers).await,
        "PUT" => match upload_file(&state, &path, &headers, body).await { Ok((entry, created)) => { let status = if created { StatusCode::CREATED } else { StatusCode::NO_CONTENT }; let mut response = status.into_response(); response.headers_mut().insert(header::ETAG, HeaderValue::from_str(&entry.etag()).unwrap()); response }, Err(err) => error(err) },
        "DELETE" => match state.store.remove(&path, &headers) { Ok(()) => StatusCode::NO_CONTENT.into_response(), Err(err) => error(err) },
        "MKCOL" => {
            if limited_body(body, MAX_JSON).await.is_ok_and(|raw| !raw.is_empty()) { return error(Error::new(StatusCode::UNSUPPORTED_MEDIA_TYPE, "mkcol_body_not_supported")); }
            match state.store.mkdir(&path) { Ok(entry) => { let mut response = StatusCode::CREATED.into_response(); response.headers_mut().insert(header::ETAG, HeaderValue::from_str(&entry.etag()).unwrap()); response }, Err(err) => error(err) }
        }
        "COPY" | "MOVE" => {
            let destination = match destination_path(&headers) { Ok(path) => path, Err(err) => return error(err) };
            let overwrite = headers.get("overwrite").and_then(|v| v.to_str().ok()).map(|v| !v.eq_ignore_ascii_case("F")).unwrap_or(true);
            let recursive = headers.get("depth").and_then(|v| v.to_str().ok()).is_none_or(|v| v != "0");
            match state.store.transfer(&path, &destination, method == Method::MOVE, overwrite, recursive, &headers) { Ok((entry, created)) => { let status = if created { StatusCode::CREATED } else { StatusCode::NO_CONTENT }; let mut response = status.into_response(); response.headers_mut().insert(header::ETAG, HeaderValue::from_str(&entry.etag()).unwrap()); response }, Err(err) => error(err) }
        }
        _ => {
            let mut response = StatusCode::METHOD_NOT_ALLOWED.into_response();
            response.headers_mut().insert(header::ALLOW, HeaderValue::from_static("OPTIONS, GET, HEAD, PUT, DELETE, PROPFIND, MKCOL, COPY, MOVE"));
            response
        }
    }
}

async fn dav_root(State(state): State<Arc<AppState>>, method: Method, headers: HeaderMap, body: Body) -> Response {
    dav(State(state), method, headers, Path(String::new()), body).await
}

fn dav_path(raw: &str) -> Result<String> {
    let decoded = percent_encoding::percent_decode_str(raw).decode_utf8().map_err(|_| Error::invalid())?;
    let path = if decoded.is_empty() { "/".to_owned() } else { format!("/{decoded}") };
    let path = path.trim_end_matches('/');
    normalize_path(if path.is_empty() { "/" } else { path })
}

fn destination_path(headers: &HeaderMap) -> Result<String> {
    let value = headers.get("destination").and_then(|v| v.to_str().ok()).ok_or_else(Error::invalid)?;
    let url = Url::parse(value).map_err(|_| Error::invalid())?;
    if url.query().is_some() || url.fragment().is_some() || url.username() != "" || url.password().is_some() { return Err(Error::invalid()); }
    let path = percent_encoding::percent_decode_str(url.path()).decode_utf8().map_err(|_| Error::invalid())?;
    if path == "/dav" || path == "/dav/" { return Ok("/".into()); }
    normalize_path(path.strip_prefix("/dav/").map(|v| format!("/{v}")).ok_or_else(Error::invalid)?)
}

async fn propfind(state: &AppState, path: &str, headers: &HeaderMap) -> Response {
    let depth = match headers.get("depth").and_then(|v| v.to_str().ok()) {
        Some("0") => 0,
        Some("infinity") => 64,
        Some("1") | None => 1,
        Some(_) => return error(Error::invalid()),
    };
    let entries = match state.store.walk(path, depth) { Ok(entries) => entries, Err(err) => return error(err) };
    let mut xml = String::from("<?xml version=\"1.0\" encoding=\"utf-8\"?><D:multistatus xmlns:D=\"DAV:\">");
    for entry in entries {
        let href = dav_href(&entry.path, entry.is_dir);
        let resource = if entry.is_dir { "<D:collection/>" } else { "" };
        xml.push_str(&format!("<D:response><D:href>{}</D:href><D:propstat><D:prop><D:displayname>{}</D:displayname><D:getcontentlength>{}</D:getcontentlength><D:getetag>{}</D:getetag><D:getcontenttype>{}</D:getcontenttype><D:resourcetype>{}</D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>", xml_escape(&href), xml_escape(&entry.name), entry.size, xml_escape(&entry.etag()), xml_escape(&entry.content_type), resource));
    }
    xml.push_str("</D:multistatus>");
    (StatusCode::MULTI_STATUS, [(header::CONTENT_TYPE, "application/xml; charset=utf-8")], xml).into_response()
}

fn dav_href(path: &str, directory: bool) -> String {
    let mut href = String::from("/dav/");
    href.push_str(&path.trim_start_matches('/').split('/').filter(|segment| !segment.is_empty()).map(|segment| percent_encoding::utf8_percent_encode(segment, percent_encoding::NON_ALPHANUMERIC).to_string()).collect::<Vec<_>>().join("/"));
    if directory && !href.ends_with('/') { href.push('/'); }
    href
}

fn xml_escape(value: &str) -> String { value.replace('&', "&amp;").replace('<', "&lt;").replace('>', "&gt;").replace('"', "&quot;").replace('\'', "&apos;") }

async fn file_response(state: &AppState, path: &str, method: Method, headers: HeaderMap) -> Response {
    let node = match state.store.lookup(path) { Ok(node) => node, Err(err) => return error(err) };
    if node.entry.is_dir { return error(Error::conflict()); }
    let manifest = match state.store.manifest(&node) { Ok(manifest) => manifest, Err(err) => return error(err) };
    let kind = manifest.carrier_kind();
    if kind.is_empty() { return error(Error::corrupt()); }
    let range = if kind == "mp4" { None } else { match requested_range(&headers, node.entry.size, &node.entry.etag()) { Ok(range) => range, Err(err) => return error(err) } };
    let (start, end) = range.unwrap_or((0, node.entry.size));
    let length = end.saturating_sub(start);
    let mut response = Response::new(Body::empty());
    *response.status_mut() = if range.is_some() { StatusCode::PARTIAL_CONTENT } else { StatusCode::OK };
    set_file_headers(&mut response, &node.entry, length, kind, range);
    if method == Method::HEAD || length == 0 { return response; }
    let segments = match segments(&manifest, start, end) { Ok(segments) => segments, Err(err) => return error(err) };
    let google = state.google.clone();
    let (tx, rx) = mpsc::channel(4);
    tokio::spawn(async move { stream_segments(google, segments, tx).await; });
    *response.body_mut() = Body::from_stream(ReceiverStream::new(rx));
    response
}

fn requested_range(headers: &HeaderMap, total: i64, etag: &str) -> Result<Option<(i64, i64)>> {
    let Some(value) = headers.get(header::RANGE).and_then(|v| v.to_str().ok()) else { return Ok(None); };
    if let Some(if_range) = headers.get(header::IF_RANGE).and_then(|v| v.to_str().ok()) {
        if if_range != etag { return Ok(None); }
    }
    if total <= 0 || !value.starts_with("bytes=") { return Err(Error::new(StatusCode::RANGE_NOT_SATISFIABLE, "range_not_satisfiable")); }
    let value = value.trim_start_matches("bytes=");
    if value.contains(',') { return Err(Error::new(StatusCode::RANGE_NOT_SATISFIABLE, "range_not_satisfiable")); }
    let (left, right) = value.split_once('-').ok_or_else(|| Error::new(StatusCode::RANGE_NOT_SATISFIABLE, "range_not_satisfiable"))?;
    let start = if left.is_empty() {
        let suffix: i64 = right.parse().map_err(|_| Error::new(StatusCode::RANGE_NOT_SATISFIABLE, "range_not_satisfiable"))?;
        if suffix <= 0 { return Err(Error::new(StatusCode::RANGE_NOT_SATISFIABLE, "range_not_satisfiable")); }
        total.saturating_sub(suffix)
    } else { left.parse().map_err(|_| Error::new(StatusCode::RANGE_NOT_SATISFIABLE, "range_not_satisfiable"))? };
    let end = if right.is_empty() { total - 1 } else { right.parse::<i64>().map_err(|_| Error::new(StatusCode::RANGE_NOT_SATISFIABLE, "range_not_satisfiable"))?.min(total - 1) };
    if start < 0 || start >= total || end < start { return Err(Error::new(StatusCode::RANGE_NOT_SATISFIABLE, "range_not_satisfiable")); }
    Ok(Some((start, end + 1)))
}

fn set_file_headers(response: &mut Response, entry: &Entry, length: i64, kind: &str, range: Option<(i64, i64)>) {
    response.headers_mut().insert(header::CONTENT_LENGTH, HeaderValue::from_str(&length.to_string()).unwrap());
    response.headers_mut().insert(header::ETAG, HeaderValue::from_str(&entry.etag()).unwrap());
    response.headers_mut().insert(header::CONTENT_TYPE, HeaderValue::from_str(if entry.content_type.is_empty() { "application/octet-stream" } else { entry.content_type.as_str() }).unwrap_or_else(|_| HeaderValue::from_static("application/octet-stream")));
    response.headers_mut().insert(header::ACCEPT_RANGES, HeaderValue::from_static(if kind == "mp4" { "none" } else { "bytes" }));
    if let Some((start, end)) = range { response.headers_mut().insert(header::CONTENT_RANGE, HeaderValue::from_str(&format!("bytes {start}-{}/{total}", end - 1, total = entry.size)).unwrap()); }
    set_last_modified(response, entry);
}

fn segments(manifest: &Manifest, start: i64, end: i64) -> Result<Vec<(RemoteObject, i64, i64)>> {
    let mut result = Vec::new();
    for part in &manifest.parts {
        let part_start = part.plan.offset;
        let part_end = part_start.checked_add(part.plan.length).ok_or_else(Error::corrupt)?;
        let from = start.max(part_start);
        let to = end.min(part_end);
        if from >= to { continue; }
        result.push((part.remote.clone(), part.carrier.payload_offset + from - part_start, to - from));
    }
    if result.is_empty() && start != end { return Err(Error::corrupt()); }
    Ok(result)
}

async fn stream_segments(google: Arc<Google>, segments: Vec<(RemoteObject, i64, i64)>, tx: mpsc::Sender<std::result::Result<bytes::Bytes, std::io::Error>>) {
    for (remote, offset, length) in segments {
        let mut response: RemoteResponse = match google.open_range(&remote, offset, length).await { Ok(response) => response, Err(err) => { let _ = tx.send(Err(std::io::Error::other(err.to_string()))).await; return; } };
        loop {
            match response.chunk().await {
                Ok(Some(chunk)) => if tx.send(Ok(chunk)).await.is_err() { return; },
                Ok(None) => break,
                Err(err) => { let _ = tx.send(Err(std::io::Error::other(err.to_string()))).await; return; }
            }
        }
    }
}

async fn upload_file(state: &AppState, path: &str, headers: &HeaderMap, body: Body) -> Result<(Entry, bool)> {
    let settings = state.store.upload_settings()?;
    if settings.large_file_format != "bmp" { return Err(Error::unsupported("large_upload_requires_bmp_v2")); }
    let operation = random_id(16);
    let temp_root = state.store.root().join("temp");
    let raw_path = temp_root.join(format!("{operation}.payload"));
    let carrier_path = temp_root.join(format!("{operation}.bmp"));
    let content_type = headers.get(header::CONTENT_TYPE).and_then(|value| value.to_str().ok()).unwrap_or("application/octet-stream").to_owned();
    let intent = state.store.begin_write(operation.clone(), path, &raw_path, content_type, headers)?;
    let result = upload_file_inner(state, &operation, path, body, &raw_path, &carrier_path, intent).await;
    let _ = fs::remove_file(&raw_path).await;
    let _ = fs::remove_file(&carrier_path).await;
    result
}

async fn upload_file_inner(state: &AppState, operation: &str, path: &str, body: Body, raw_path: &FsPath, carrier_path: &FsPath, intent: storage::WriteIntent) -> Result<(Entry, bool)> {
    let mut file = tokio::fs::OpenOptions::new().write(true).create_new(true).open(raw_path).await?;
    let mut stream = body.into_data_stream();
    let mut size = 0i64;
    while let Some(chunk) = stream.next().await {
        let chunk = chunk.map_err(|_| Error::new(StatusCode::REQUEST_TIMEOUT, "upload_interrupted"))?;
        size = size.checked_add(chunk.len() as i64).ok_or_else(Error::corrupt)?;
        if size > MAX_BMP_PAYLOAD_SIZE { state.store.job_state(operation, "aborted")?; return Err(Error::unsupported("large_upload_unsupported")); }
        file.write_all(&chunk).await?;
    }
    file.sync_all().await?;
    drop(file);
    state.store.job_state(operation, "sealed")?;
    let carrier = build_bmp(raw_path, carrier_path, size).await?;
    let filename = path.rsplit('/').next().filter(|value| !value.is_empty()).unwrap_or("file");
    state.store.job_state(operation, "uploading")?;
    let remote = match state.google.upload(&intent.bucket.album.account_id, filename, carrier_path, &carrier).await {
        Ok(remote) => remote,
        Err(err) => { let _ = state.store.job_state(operation, "uncertain"); return Err(err); }
    };
    let mut manifest = Manifest { version: 1, logical_size: size, policy: UploadPolicy { format: "bmp".into(), part_size: MAX_BMP_CARRIER_SIZE }, parts: vec![ObjectPart { plan: PartPlan { index: 0, offset: 0, length: size, kind: "bmp".into(), budget: MAX_BMP_CARRIER_SIZE }, carrier, remote, upload_state: "confirmed".into(), album_state: "".into(), trash_state: "".into() }], album_states: Default::default() };
    let object = state.store.record_remote(&intent, &manifest)?;
    let album = if intent.bucket.album.id.is_empty() { state.google.create_album(&intent.bucket.name, &manifest.parts[0].remote).await } else { Ok(intent.bucket.album.id.clone()) };
    let album = match album { Ok(album) => album, Err(err) => { let _ = state.store.job_state(operation, "uncertain"); return Err(err); } };
    if let Err(err) = state.google.add_to_album(&album, &manifest.parts[0].remote).await { let _ = state.store.job_state(operation, "uncertain"); return Err(err); }
    manifest.parts[0].album_state = "attached".into();
    manifest.album_states.insert(album.clone(), vec!["attached".into()]);
    state.store.record_album(&intent, &album, object, &manifest)?;
    let entry = state.store.publish(&intent, object, &manifest).map_err(|err| { let _ = state.store.job_state(operation, "uncertain"); err })?;
    Ok((entry, intent.existing.is_none()))
}

async fn build_bmp(raw_path: &FsPath, carrier_path: &FsPath, payload_size: i64) -> Result<Carrier> {
    if !(0..=MAX_BMP_PAYLOAD_SIZE).contains(&payload_size) { return Err(Error::unsupported("large_upload_unsupported")); }
    let height = (BMP_METADATA_SIZE + payload_size + BMP_ROW_STRIDE - 1) / BMP_ROW_STRIDE;
    let pixel_size = height.checked_mul(BMP_ROW_STRIDE).ok_or_else(Error::corrupt)?;
    let carrier_size = BMP_HEADER_SIZE.checked_add(pixel_size).ok_or_else(Error::corrupt)?;
    let padding = carrier_size - BMP_PAYLOAD_OFFSET - payload_size;
    let mut prefix = vec![0u8; BMP_PAYLOAD_OFFSET as usize];
    prefix[0..2].copy_from_slice(b"BM");
    prefix[2..6].copy_from_slice(&(carrier_size as u32).to_le_bytes());
    prefix[10..14].copy_from_slice(&(BMP_HEADER_SIZE as u32).to_le_bytes());
    prefix[14..18].copy_from_slice(&40u32.to_le_bytes());
    prefix[18..22].copy_from_slice(&1024u32.to_le_bytes());
    prefix[22..26].copy_from_slice(&(height as u32).to_le_bytes());
    prefix[26..28].copy_from_slice(&1u16.to_le_bytes());
    prefix[28..30].copy_from_slice(&24u16.to_le_bytes());
    prefix[34..38].copy_from_slice(&(pixel_size as u32).to_le_bytes());
    prefix[54..62].copy_from_slice(b"GPSTBMP!");
    prefix[62..66].copy_from_slice(&2u32.to_le_bytes());
    prefix[70..78].copy_from_slice(&(payload_size as u64).to_le_bytes());
    let mut input = tokio::fs::File::open(raw_path).await?;
    let mut output = tokio::fs::File::create_new(carrier_path).await?;
    let mut digest = Sha1::new();
    output.write_all(&prefix).await?;
    digest.update(&prefix);
    let mut buffer = vec![0u8; 64 * 1024];
    loop {
        let read = input.read(&mut buffer).await?;
        if read == 0 { break; }
        output.write_all(&buffer[..read]).await?;
        digest.update(&buffer[..read]);
    }
    let zeros = vec![0u8; 64 * 1024];
    let mut remaining = padding;
    while remaining > 0 {
        let count = remaining.min(zeros.len() as i64) as usize;
        output.write_all(&zeros[..count]).await?;
        digest.update(&zeros[..count]);
        remaining -= count as i64;
    }
    output.sync_all().await?;
    Ok(Carrier { format: "guludrive-bmp-v2".into(), sha1: auth::hex(&digest.finalize()), size: carrier_size, payload_offset: BMP_PAYLOAD_OFFSET, payload_size })
}

fn set_last_modified(response: &mut Response, entry: &Entry) {
    if let Ok(seconds) = u64::try_from(entry.mod_time.timestamp()) {
        let date = httpdate::fmt_http_date(SystemTime::UNIX_EPOCH + Duration::from_secs(seconds));
        if let Ok(value) = HeaderValue::from_str(&date) { response.headers_mut().insert(header::LAST_MODIFIED, value); }
    }
}


fn default_data_root() -> std::result::Result<PathBuf, Box<dyn std::error::Error>> {
    if let Ok(value) = env::var("GULUDRIVE_DATA_DIR") {
        return Ok(PathBuf::from(value));
    }
    let executable = env::current_exe()?;
    let executable = executable.canonicalize()?;
    executable.parent().map(FsPath::to_path_buf).ok_or_else(|| "Rust service executable has no parent directory".into())
}

#[tokio::main]
async fn main() -> std::result::Result<(), Box<dyn std::error::Error>> {
    let addr = env::var("GULUDRIVE_LISTEN").unwrap_or_else(|_| "127.0.0.1:8787".into()).parse()?;
    let root = default_data_root()?;
    let store = Arc::new(Storage::open(root)?);
    store.recover().map_err(|err| err.to_string())?;
    let public_origin = env::var("GULUDRIVE_ORIGIN").ok();
    let security = Arc::new(auth::Security::load(&store).map_err(|err| err.to_string())?);
    let ready_token = env::var("GULUDRIVE_READY_TOKEN").unwrap_or_default();
    let google = Arc::new(Google::new(Arc::clone(&store), env::var("GULUDRIVE_PROXY").ok().as_deref(), env::var("GULUDRIVE_TEST_ORIGIN").ok().as_deref()).map_err(|err| err.to_string())?);
    let state = Arc::new(AppState { store, security, google, public_origin, ready_token });
    let app = Router::new()
        .route("/api", any(api_root))
        .route("/api/status", get(status))
        .route("/api/{*path}", any(api_dispatch))
        .route("/dav", any(dav_root))
        .route("/dav/{*path}", any(dav))
        .with_state(state)
        .layer(TraceLayer::new_for_http());
    let listener = TcpListener::bind(addr).await?;
    eprintln!("GuluDrive Rust service listening on http://{addr}");
    axum::serve(listener, app).await?;
    Ok(())
}
