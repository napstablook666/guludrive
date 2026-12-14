mod auth;
mod dav;
mod error;
mod file;
mod google;
mod model;
mod storage;
mod web;
mod wire;

use axum::{
    Router,
    body::Body,
    extract::{Path, Query, State},
    http::{HeaderMap, HeaderValue, Method, StatusCode, header},
    response::{IntoResponse, Response},
    routing::{any, get},
};
use futures_util::StreamExt;
use serde::{Deserialize, Serialize, de::DeserializeOwned};
use sha1::{Digest, Sha1};
use std::{
    collections::HashMap,
    env,
    path::{Path as FsPath, PathBuf},
    sync::Arc,
};
use tokio::{
    fs,
    io::{AsyncReadExt, AsyncWriteExt},
    net::TcpListener,
};
use tower_http::trace::TraceLayer;

use crate::{
    auth::{origin_gate, random_id},
    error::{Error, Result},
    google::Google,
    model::{Carrier, Entry, Manifest, ObjectPart, PartPlan, UploadPolicy},
    storage::{Storage, normalize_path},
};

const MAX_JSON: usize = 64 << 10;
const BMP_HEADER_SIZE: i64 = 54;
const BMP_METADATA_SIZE: i64 = 32;
const BMP_PAYLOAD_OFFSET: i64 = BMP_HEADER_SIZE + BMP_METADATA_SIZE;
const BMP_ROW_STRIDE: i64 = 1024 * 3;
const MAX_BMP_CARRIER_SIZE: i64 = 150_000_000;
const MAX_BMP_PAYLOAD_SIZE: i64 =
    (MAX_BMP_CARRIER_SIZE - BMP_HEADER_SIZE) / BMP_ROW_STRIDE * BMP_ROW_STRIDE - BMP_METADATA_SIZE;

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

fn error(err: Error) -> Response {
    err.into_response()
}

async fn limited_body(body: Body, limit: usize) -> Result<Vec<u8>> {
    let mut result = Vec::new();
    let mut stream = body.into_data_stream();
    while let Some(chunk) = stream.next().await {
        let chunk = chunk.map_err(|_| Error::invalid())?;
        if chunk.len() > limit.saturating_sub(result.len()) {
            return Err(Error::new(
                StatusCode::PAYLOAD_TOO_LARGE,
                "request_too_large",
            ));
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
        .ok_or_else(|| {
            Error::new(
                StatusCode::UNSUPPORTED_MEDIA_TYPE,
                "json_content_type_required",
            )
        })?;
    if value.split(';').next().map(str::trim) != Some("application/json") {
        return Err(Error::new(
            StatusCode::UNSUPPORTED_MEDIA_TYPE,
            "json_content_type_required",
        ));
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
        && headers
            .get("x-guludrive-ready")
            .and_then(|value| value.to_str().ok())
            == Some(state.ready_token.as_str());
    if !ready_probe {
        if let Err(err) = state.security.session(&headers) {
            return error(err);
        }
    }
    let ready = state
        .store
        .accounts()
        .map(|accounts| accounts.iter().any(|account| account.selected))
        .unwrap_or(false);
    json(
        StatusCode::OK,
        &StatusView {
            version: "rust-service-0.5.0",
            service: "rust",
            dav: "ready",
            google_ready: ready,
            gdirect: GDirectView {
                enabled: false,
                ip: "",
                selecting: false,
            },
            ready_token: ready_probe.then(|| state.ready_token.clone()),
        },
    )
}

async fn api_root(
    State(state): State<Arc<AppState>>,
    method: Method,
    headers: HeaderMap,
) -> Response {
    if method == Method::GET {
        return status(State(state), headers).await;
    }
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
            if let Err(err) = origin_gate(&headers, state.public_origin.as_deref(), &method, true) {
                return error(err);
            }
            return match state.security.initialized() {
                Ok(initialized) => json(
                    StatusCode::OK,
                    &serde_json::json!({"initialized": initialized}),
                ),
                Err(err) => error(err),
            };
        }
        ("setup", Method::POST) => {
            if let Err(err) = origin_gate(&headers, state.public_origin.as_deref(), &method, true) {
                return error(err);
            }
            if let Err(err) = json_content_type(&headers) {
                return error(err);
            }
            let input: SetupInput = match json_body(body).await {
                Ok(value) => value,
                Err(err) => return error(err),
            };
            return match state
                .security
                .setup(&state.store, input.username, input.password)
                .await
            {
                Ok(()) => json(StatusCode::OK, &serde_json::json!({"initialized": true})),
                Err(err) => error(err),
            };
        }
        ("session", Method::POST) => {
            let secure = match origin_gate(&headers, state.public_origin.as_deref(), &method, true)
            {
                Ok(secure) => secure,
                Err(err) => return error(err),
            };
            if let Err(err) = json_content_type(&headers) {
                return error(err);
            }
            let input: SetupInput = match json_body(body).await {
                Ok(value) => value,
                Err(err) => return error(err),
            };
            return match state
                .security
                .login(input.username, input.password, secure)
                .await
            {
                Ok(cookie) => {
                    let mut response = json(
                        StatusCode::OK,
                        &serde_json::json!({"ok": true, "username": state.security.username().unwrap_or_default()}),
                    );
                    response.headers_mut().insert(header::SET_COOKIE, cookie);
                    response
                }
                Err(err) => error(err),
            };
        }
        ("session", Method::DELETE) => {
            let secure = match origin_gate(&headers, state.public_origin.as_deref(), &method, true)
            {
                Ok(secure) => secure,
                Err(err) => return error(err),
            };
            return match state.security.logout(&headers, secure) {
                Ok(cookie) => {
                    let mut response = StatusCode::NO_CONTENT.into_response();
                    response.headers_mut().insert(header::SET_COOKIE, cookie);
                    response
                }
                Err(err) => error(err),
            };
        }
        _ => {}
    }

    let secure = match secure_request(&state, &headers, &method) {
        Ok(secure) => secure,
        Err(err) => return error(err),
    };
    let _ = secure;

    match (path, method.clone()) {
        ("admin", Method::GET) => match state.security.username() {
            Ok(username) => json(StatusCode::OK, &serde_json::json!({"username": username})),
            Err(err) => error(err),
        },
        ("admin", Method::PATCH) => {
            if let Err(err) = json_content_type(&headers) {
                return error(err);
            }
            let input: AdminInput = match json_body(body).await {
                Ok(value) => value,
                Err(err) => return error(err),
            };
            match state
                .security
                .change(
                    &state.store,
                    input.current_password,
                    input.username,
                    input.password,
                )
                .await
            {
                Ok(username) => json(StatusCode::OK, &serde_json::json!({"username": username})),
                Err(err) => error(err),
            }
        }
        ("status", Method::GET) => status(State(state), headers).await,
        ("accounts", Method::GET) => match state.store.accounts() {
            Ok(accounts) => json(StatusCode::OK, &serde_json::json!({"accounts": accounts})),
            Err(err) => error(err),
        },
        ("accounts/google", Method::POST) => {
            error(Error::unsupported("google_login_not_supported"))
        }
        (value, Method::POST) if value.starts_with("accounts/") && value.ends_with("/select") => {
            let id = value
                .trim_start_matches("accounts/")
                .trim_end_matches("/select");
            match state.store.select_account(id) {
                Ok(()) => json(StatusCode::OK, &serde_json::json!({"ok": true})),
                Err(err) => error(err),
            }
        }
        (value, Method::DELETE) if value.starts_with("accounts/") => {
            let id = value.trim_start_matches("accounts/");
            match state.store.remove_account(id) {
                Ok(()) => json(StatusCode::OK, &serde_json::json!({"ok": true})),
                Err(err) => error(err),
            }
        }
        ("buckets", Method::GET) => match state.store.buckets() {
            Ok(buckets) => json(StatusCode::OK, &serde_json::json!({"buckets": buckets})),
            Err(err) => error(err),
        },
        ("buckets", Method::POST) => {
            if let Err(err) = json_content_type(&headers) {
                return error(err);
            }
            let input: BucketInput = match json_body(body).await {
                Ok(value) => value,
                Err(err) => return error(err),
            };
            let path = format!("/{}", input.name);
            match state.store.mkdir(&path) {
                Ok(entry) => {
                    let mut response =
                        json(StatusCode::CREATED, &serde_json::json!({"entry": entry}));
                    response
                        .headers_mut()
                        .insert(header::ETAG, HeaderValue::from_str(&entry.etag()).unwrap());
                    response
                }
                Err(err) => error(err),
            }
        }
        ("directories", Method::POST) => {
            if let Err(err) = json_content_type(&headers) {
                return error(err);
            }
            let input: PathInput = match json_body(body).await {
                Ok(value) => value,
                Err(err) => return error(err),
            };
            let path = match normalize_path(&input.path) {
                Ok(path) if path != "/" => path,
                Ok(_) => return error(Error::invalid()),
                Err(err) => return error(err),
            };
            match state.store.mkdir(&path) {
                Ok(entry) => {
                    let mut response =
                        json(StatusCode::CREATED, &serde_json::json!({"entry": entry}));
                    response
                        .headers_mut()
                        .insert(header::ETAG, HeaderValue::from_str(&entry.etag()).unwrap());
                    response
                }
                Err(err) => error(err),
            }
        }
        ("files", Method::GET) => {
            let path = match query_path(&query) {
                Ok(path) => path,
                Err(err) => return error(err),
            };
            match state.store.list(&path) {
                Ok(listing) => json(StatusCode::OK, &listing),
                Err(err) => error(err),
            }
        }
        ("files", Method::PUT) => {
            let path = match query_path(&query) {
                Ok(path) => path,
                Err(err) => return error(err),
            };
            match upload_file(&state, &path, &headers, body).await {
                Ok((entry, _)) => {
                    let mut response =
                        json(StatusCode::CREATED, &serde_json::json!({"entry": entry}));
                    response
                        .headers_mut()
                        .insert(header::ETAG, HeaderValue::from_str(&entry.etag()).unwrap());
                    response
                }
                Err(err) => error(err),
            }
        }
        ("files", Method::DELETE) => {
            let path = match query_path(&query) {
                Ok(path) => path,
                Err(err) => return error(err),
            };
            match state.store.remove(&path, &headers) {
                Ok(()) => json(StatusCode::OK, &serde_json::json!({"ok": true})),
                Err(err) => error(err),
            }
        }
        ("file", Method::GET) | ("file", Method::HEAD) => {
            let path = match query_path(&query) {
                Ok(path) => path,
                Err(err) => return error(err),
            };
            file::response(&state, &path, method.clone(), headers, false).await
        }
        ("copy", Method::POST) | ("move", Method::POST) => {
            if let Err(err) = json_content_type(&headers) {
                return error(err);
            }
            let input: TransferInput = match json_body(body).await {
                Ok(value) => value,
                Err(err) => return error(err),
            };
            let source = match normalize_path(&input.source) {
                Ok(path) => path,
                Err(err) => return error(err),
            };
            let destination = match normalize_path(&input.destination) {
                Ok(path) => path,
                Err(err) => return error(err),
            };
            match state.store.transfer(
                &source,
                &destination,
                path == "move",
                input.overwrite,
                input.recursive,
                &headers,
            ) {
                Ok((entry, created)) => {
                    let status = if created {
                        StatusCode::CREATED
                    } else {
                        StatusCode::NO_CONTENT
                    };
                    json(status, &serde_json::json!({"entry": entry}))
                }
                Err(err) => error(err),
            }
        }
        ("upload-settings", Method::GET) => match state.store.upload_settings() {
            Ok(settings) => json(StatusCode::OK, &settings),
            Err(err) => error(err),
        },
        ("upload-settings", Method::PUT) => {
            if let Err(err) = json_content_type(&headers) {
                return error(err);
            }
            let settings: model::UploadSettings = match json_body(body).await {
                Ok(value) => value,
                Err(err) => return error(err),
            };
            if let Err(err) = settings.validate() {
                return error(err);
            }
            let values = [
                (
                    "upload.large_file_format",
                    settings.large_file_format.as_str(),
                ),
                ("upload.mp4_part_size", &settings.mp4_part_size.to_string()),
                ("upload.bmp_part_size", &settings.bmp_part_size.to_string()),
            ];
            match state.store.save_settings(&values) {
                Ok(()) => json(StatusCode::OK, &settings),
                Err(err) => error(err),
            }
        }
        ("download-settings", Method::GET) | ("download-settings", Method::PUT) => {
            error(Error::unsupported("download_settings_not_implemented"))
        }
        ("download-links", Method::POST) => {
            error(Error::unsupported("download_links_not_implemented"))
        }
        ("proxy-script", Method::POST) => error(Error::unsupported("worker_proxy_not_supported")),
        ("gdirect/refresh", Method::POST) => error(Error::unsupported("gdirect_not_supported")),
        _ => error(Error::not_found()),
    }
}

fn query_path(query: &HashMap<String, String>) -> Result<String> {
    let value = query.get("path").ok_or_else(Error::invalid)?;
    normalize_path(value)
}

async fn upload_file(
    state: &AppState,
    path: &str,
    headers: &HeaderMap,
    body: Body,
) -> Result<(Entry, bool)> {
    let settings = state.store.upload_settings()?;
    if settings.large_file_format != "bmp" {
        return Err(Error::unsupported("large_upload_requires_bmp_v2"));
    }
    let operation = random_id(16);
    let temp_root = state.store.root().join("temp");
    let raw_path = temp_root.join(format!("{operation}.payload"));
    let carrier_path = temp_root.join(format!("{operation}.bmp"));
    let content_type = headers
        .get(header::CONTENT_TYPE)
        .and_then(|value| value.to_str().ok())
        .unwrap_or("application/octet-stream")
        .to_owned();
    let intent =
        state
            .store
            .begin_write(operation.clone(), path, &raw_path, content_type, headers)?;
    let result = upload_file_inner(
        state,
        &operation,
        path,
        body,
        &raw_path,
        &carrier_path,
        intent,
    )
    .await;
    let _ = fs::remove_file(&raw_path).await;
    let _ = fs::remove_file(&carrier_path).await;
    result
}

async fn upload_file_inner(
    state: &AppState,
    operation: &str,
    path: &str,
    body: Body,
    raw_path: &FsPath,
    carrier_path: &FsPath,
    intent: storage::WriteIntent,
) -> Result<(Entry, bool)> {
    let mut file = tokio::fs::OpenOptions::new()
        .write(true)
        .create_new(true)
        .open(raw_path)
        .await?;
    let mut stream = body.into_data_stream();
    let mut size = 0i64;
    while let Some(chunk) = stream.next().await {
        let chunk =
            chunk.map_err(|_| Error::new(StatusCode::REQUEST_TIMEOUT, "upload_interrupted"))?;
        size = size
            .checked_add(chunk.len() as i64)
            .ok_or_else(Error::corrupt)?;
        if size > MAX_BMP_PAYLOAD_SIZE {
            state.store.job_state(operation, "aborted")?;
            return Err(Error::unsupported("large_upload_unsupported"));
        }
        file.write_all(&chunk).await?;
    }
    file.sync_all().await?;
    drop(file);
    state.store.job_state(operation, "sealed")?;
    let carrier = build_bmp(raw_path, carrier_path, size).await?;
    let filename = path
        .rsplit('/')
        .next()
        .filter(|value| !value.is_empty())
        .unwrap_or("file");
    state.store.job_state(operation, "uploading")?;
    let remote = match state
        .google
        .upload(
            &intent.bucket.album.account_id,
            filename,
            carrier_path,
            &carrier,
        )
        .await
    {
        Ok(remote) => remote,
        Err(err) => {
            let _ = state.store.job_state(operation, "uncertain");
            return Err(err);
        }
    };
    let mut manifest = Manifest {
        version: 1,
        logical_size: size,
        policy: UploadPolicy {
            format: "bmp".into(),
            part_size: MAX_BMP_CARRIER_SIZE,
        },
        parts: vec![ObjectPart {
            plan: PartPlan {
                index: 0,
                offset: 0,
                length: size,
                kind: "bmp".into(),
                budget: MAX_BMP_CARRIER_SIZE,
            },
            carrier,
            remote,
            upload_state: "confirmed".into(),
            album_state: "".into(),
            trash_state: "".into(),
        }],
        album_states: Default::default(),
    };
    let object = state.store.record_remote(&intent, &manifest)?;
    let album = if intent.bucket.album.id.is_empty() {
        state
            .google
            .create_album(&intent.bucket.name, &manifest.parts[0].remote)
            .await
    } else {
        Ok(intent.bucket.album.id.clone())
    };
    let album = match album {
        Ok(album) => album,
        Err(err) => {
            let _ = state.store.job_state(operation, "uncertain");
            return Err(err);
        }
    };
    if let Err(err) = state
        .google
        .add_to_album(&album, &manifest.parts[0].remote)
        .await
    {
        let _ = state.store.job_state(operation, "uncertain");
        return Err(err);
    }
    manifest.parts[0].album_state = "attached".into();
    manifest
        .album_states
        .insert(album.clone(), vec!["attached".into()]);
    state
        .store
        .record_album(&intent, &album, object, &manifest)?;
    let entry = state
        .store
        .publish(&intent, object, &manifest)
        .inspect_err(|_err| {
            let _ = state.store.job_state(operation, "uncertain");
        })?;
    Ok((entry, intent.existing.is_none()))
}

async fn build_bmp(raw_path: &FsPath, carrier_path: &FsPath, payload_size: i64) -> Result<Carrier> {
    if !(0..=MAX_BMP_PAYLOAD_SIZE).contains(&payload_size) {
        return Err(Error::unsupported("large_upload_unsupported"));
    }
    let height = (BMP_METADATA_SIZE + payload_size + BMP_ROW_STRIDE - 1) / BMP_ROW_STRIDE;
    let pixel_size = height
        .checked_mul(BMP_ROW_STRIDE)
        .ok_or_else(Error::corrupt)?;
    let carrier_size = BMP_HEADER_SIZE
        .checked_add(pixel_size)
        .ok_or_else(Error::corrupt)?;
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
        if read == 0 {
            break;
        }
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
    Ok(Carrier {
        format: "guludrive-bmp-v2".into(),
        sha1: auth::hex(&digest.finalize()),
        size: carrier_size,
        payload_offset: BMP_PAYLOAD_OFFSET,
        payload_size,
    })
}

fn default_data_root() -> std::result::Result<PathBuf, Box<dyn std::error::Error>> {
    if let Ok(value) = env::var("GULUDRIVE_DATA_DIR") {
        return Ok(PathBuf::from(value));
    }
    let executable = env::current_exe()?;
    let executable = executable.canonicalize()?;
    executable
        .parent()
        .map(FsPath::to_path_buf)
        .ok_or_else(|| "Rust service executable has no parent directory".into())
}

async fn shutdown_signal() {
    #[cfg(unix)]
    {
        let mut terminate =
            tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())
                .expect("register SIGTERM handler");
        tokio::select! {
            _ = tokio::signal::ctrl_c() => {},
            _ = terminate.recv() => {},
        }
    }
    #[cfg(not(unix))]
    {
        let _ = tokio::signal::ctrl_c().await;
    }
}

#[tokio::main]
async fn main() -> std::result::Result<(), Box<dyn std::error::Error>> {
    let addr: std::net::SocketAddr = env::var("GULUDRIVE_LISTEN")
        .unwrap_or_else(|_| "127.0.0.1:8787".into())
        .parse()?;
    let root = default_data_root()?;
    let store = Arc::new(Storage::open(root)?);
    store.recover().map_err(|err| err.to_string())?;
    let public_origin = env::var("GULUDRIVE_ORIGIN").ok();
    let security = Arc::new(auth::Security::load(&store).map_err(|err| err.to_string())?);
    let ready_token = env::var("GULUDRIVE_READY_TOKEN").unwrap_or_default();
    let google = Arc::new(
        Google::new(
            Arc::clone(&store),
            env::var("GULUDRIVE_PROXY").ok().as_deref(),
            env::var("GULUDRIVE_TEST_ORIGIN").ok().as_deref(),
        )
        .map_err(|err| err.to_string())?,
    );
    let state = Arc::new(AppState {
        store,
        security,
        google,
        public_origin,
        ready_token,
    });
    let app = Router::new()
        .route("/", get(web::index))
        .route("/assets/{*path}", get(web::asset))
        .route("/api", any(api_root))
        .route("/api/status", get(status))
        .route("/api/{*path}", any(api_dispatch))
        .route("/dav", any(dav::handle))
        .route("/dav/", any(dav::handle))
        .route("/dav/{*path}", any(dav::handle))
        .fallback(web::fallback)
        .with_state(state)
        .layer(TraceLayer::new_for_http());
    let listener = TcpListener::bind(addr).await?;
    eprintln!("GuluDrive Rust service listening on http://{addr}");
    axum::serve(listener, app)
        .with_graceful_shutdown(shutdown_signal())
        .await?;
    Ok(())
}
