use axum::{
    body::Body,
    extract::{Path, State},
    http::{header, HeaderMap, HeaderValue, Method, StatusCode},
    response::{IntoResponse, Response},
    routing::{any, get},
    Router,
};
use std::{env, net::SocketAddr, path::{Path as FsPath, PathBuf}, sync::Arc};
use tokio::{fs, io::{AsyncReadExt, AsyncSeekExt, AsyncWriteExt}, net::TcpListener};
use tower_http::trace::TraceLayer;

#[derive(Clone)]
struct AppState {
    root: Arc<PathBuf>,
    auth_secret: Option<String>,
    allowed_host: String,
    allowed_origin: Option<String>,
}

fn response(status: StatusCode, text: &'static str) -> Response { (status, text).into_response() }

fn authorize(state: &AppState, headers: &HeaderMap) -> Result<(), Response> {
    if let Some(expected) = &state.auth_secret {
        let actual = headers.get(header::AUTHORIZATION).and_then(|v| v.to_str().ok())
            .and_then(|v| v.strip_prefix("Bearer "));
        if actual != Some(expected.as_str()) { return Err(response(StatusCode::UNAUTHORIZED, "authentication required\n")); }
    }
    if let Some(host) = headers.get(header::HOST).and_then(|v| v.to_str().ok()) {
        if host != state.allowed_host && host != format!("localhost:{}", state.allowed_host.rsplit(':').next().unwrap_or("8787")) {
            return Err(response(StatusCode::MISDIRECTED_REQUEST, "invalid host\n"));
        }
    }
    if let Some(origin) = headers.get(header::ORIGIN).and_then(|v| v.to_str().ok()) {
        let allowed = state.allowed_origin.as_deref().unwrap_or("http://127.0.0.1:8787");
        if !origin.eq_ignore_ascii_case(allowed) { return Err(response(StatusCode::FORBIDDEN, "origin not allowed\n")); }
    }
    Ok(())
}

fn safe_path(root: &FsPath, encoded: &str) -> Option<PathBuf> {
    let mut result = root.to_path_buf();
    for part in encoded.split('/') {
        if part == ".." || part.contains('\\') { return None; }
        if part.is_empty() || part == "." { continue; }
        result.push(part);
    }
    Some(result)
}

fn xml_escape(value: &str) -> String {
    value.replace('&', "&amp;").replace('<', "&lt;").replace('>', "&gt;").replace('"', "&quot;").replace('\'', "&apos;")
}

async fn status(State(state): State<Arc<AppState>>, headers: HeaderMap) -> Response {
    if let Err(r) = authorize(&state, &headers) { return r; }
    (StatusCode::OK, [(header::CONTENT_TYPE, "application/json")], r#"{"version":"rust-service-0.4.0","service":"rust","dav":"ready"}"#).into_response()
}

async fn propfind(path: PathBuf, depth: Option<&str>, root: &FsPath) -> Response {
    let meta = match fs::metadata(&path).await { Ok(m) => m, Err(_) => return response(StatusCode::NOT_FOUND, "not found\n") };
    let mut entries = vec![(path.clone(), meta)];
    if entries[0].1.is_dir() && depth != Some("0") {
        let mut dir = match fs::read_dir(&path).await { Ok(d) => d, Err(_) => return response(StatusCode::FORBIDDEN, "directory unreadable\n") };
        loop {
            match dir.next_entry().await {
                Ok(Some(entry)) => if let Ok(meta) = entry.metadata().await { entries.push((entry.path(), meta)); },
                Ok(None) => break,
                Err(_) => return response(StatusCode::INTERNAL_SERVER_ERROR, "directory read failed\n"),
            }
        }
    }
    let mut xml = String::from("<?xml version=\"1.0\" encoding=\"utf-8\"?><D:multistatus xmlns:D=\"DAV:\">");
    for (entry_path, meta) in entries {
        let relative = entry_path.strip_prefix(root).unwrap_or(&entry_path).to_string_lossy().replace('\\', "/");
        let href_path = relative.split('/').filter(|s| !s.is_empty()).map(|s| percent_encoding::utf8_percent_encode(s, percent_encoding::NON_ALPHANUMERIC).to_string()).collect::<Vec<_>>().join("/");
        let href = format!("/dav/{}{}", href_path, if meta.is_dir() { "/" } else { "" });
        let name = entry_path.file_name().and_then(|n| n.to_str()).unwrap_or("");
        xml.push_str(&format!("<D:response><D:href>{}</D:href><D:propstat><D:prop><D:displayname>{}</D:displayname><D:getcontentlength>{}</D:getcontentlength><D:resourcetype>{}</D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>", xml_escape(&href), xml_escape(name), if meta.is_file() { meta.len() } else { 0 }, if meta.is_dir() { "<D:collection/>" } else { "" }));
    }
    xml.push_str("</D:multistatus>");
    (StatusCode::MULTI_STATUS, [(header::CONTENT_TYPE, "application/xml; charset=utf-8")], xml).into_response()
}

async fn file_response(path: PathBuf, method: Method, headers: HeaderMap) -> Response {
    let meta = match fs::metadata(&path).await { Ok(m) if m.is_file() => m, _ => return response(StatusCode::NOT_FOUND, "not found\n") };
    let total = meta.len();
    let mut start = 0u64;
    let mut end = total.saturating_sub(1);
    let mut partial = false;
    if let Some(value) = headers.get(header::RANGE).and_then(|v| v.to_str().ok()).filter(|v| v.starts_with("bytes=")) {
        if headers.get(header::IF_RANGE).and_then(|v| v.to_str().ok()).is_none_or(|tag| tag == format!("\"{}-{}\"", meta.len(), meta.modified().ok().and_then(|m| m.duration_since(std::time::UNIX_EPOCH).ok()).map(|d| d.as_secs()).unwrap_or(0))) {
            let mut parts = value.trim_start_matches("bytes=").split('-');
            let left = parts.next().unwrap_or("");
            let right = parts.next().unwrap_or("");
            if left.is_empty() {
                let suffix = right.parse::<u64>().unwrap_or(0);
                if suffix == 0 || total == 0 { return range_error(total); }
                start = total.saturating_sub(suffix);
            } else {
                start = match left.parse::<u64>() { Ok(v) => v, Err(_) => return range_error(total) };
                if !right.is_empty() { end = match right.parse::<u64>() { Ok(v) if v >= start => v.min(total.saturating_sub(1)), _ => return range_error(total) }; }
            }
            if start >= total { return range_error(total); }
            partial = true;
        }
    }
    let length = if total == 0 { 0 } else { end.saturating_sub(start).saturating_add(1) };
    let mut out = Response::new(Body::empty());
    *out.status_mut() = if partial { StatusCode::PARTIAL_CONTENT } else { StatusCode::OK };
    out.headers_mut().insert(header::CONTENT_LENGTH, HeaderValue::from_str(&length.to_string()).unwrap());
    out.headers_mut().insert(header::ACCEPT_RANGES, HeaderValue::from_static("bytes"));
    if partial { out.headers_mut().insert(header::CONTENT_RANGE, HeaderValue::from_str(&format!("bytes {start}-{end}/{total}")).unwrap()); }
    let mime = mime_guess::from_path(&path).first_or_octet_stream();
    out.headers_mut().insert(header::CONTENT_TYPE, HeaderValue::from_str(mime.as_ref()).unwrap());
    if method == Method::HEAD || length == 0 { return out; }
    let (tx, rx) = tokio::sync::mpsc::channel::<Result<bytes::Bytes, std::io::Error>>(4);
    let file_path = path.clone();
    tokio::spawn(async move {
        let mut file = match fs::File::open(file_path).await { Ok(f) => f, Err(e) => { let _ = tx.send(Err(e)).await; return; } };
        if let Err(e) = file.seek(std::io::SeekFrom::Start(start)).await { let _ = tx.send(Err(e)).await; return; }
        let mut remaining = length;
        let mut buf = vec![0u8; 64 * 1024];
        while remaining > 0 {
            let limit = buf.len().min(remaining as usize);
            match file.read(&mut buf[..limit]).await {
                Ok(0) => break,
                Ok(n) => { remaining -= n as u64; if tx.send(Ok(bytes::Bytes::copy_from_slice(&buf[..n]))).await.is_err() { break; } },
                Err(e) => { let _ = tx.send(Err(e)).await; break; },
            }
        }
    });
    *out.body_mut() = Body::from_stream(tokio_stream::wrappers::ReceiverStream::new(rx));
    out
}

fn range_error(total: u64) -> Response { (StatusCode::RANGE_NOT_SATISFIABLE, [(header::CONTENT_RANGE, format!("bytes */{total}"))], "").into_response() }

async fn dav(State(state): State<Arc<AppState>>, method: Method, headers: HeaderMap, Path(path): Path<String>, body: Body) -> Response {
    if let Err(r) = authorize(&state, &headers) { return r; }
    let Some(target) = safe_path(&state.root, &path) else { return response(StatusCode::BAD_REQUEST, "invalid path\n") };
    if method.as_str() == "PROPFIND" { return propfind(target, headers.get("depth").and_then(|v| v.to_str().ok()), &state.root).await; }
    if method == Method::GET || method == Method::HEAD { return file_response(target, method, headers).await; }
    if method != Method::PUT { return response(StatusCode::METHOD_NOT_ALLOWED, "method not supported\n"); }
    let parent = target.parent().unwrap_or(&state.root);
    if fs::create_dir_all(parent).await.is_err() { return response(StatusCode::INTERNAL_SERVER_ERROR, "directory creation failed\n"); }
    let temp = match tempfile::NamedTempFile::new_in(parent) { Ok(t) => t, Err(_) => return response(StatusCode::INTERNAL_SERVER_ERROR, "temporary file creation failed\n") };
    let temp_path = temp.path().to_path_buf();
    let reopened = match temp.reopen() { Ok(file) => file, Err(_) => return response(StatusCode::INTERNAL_SERVER_ERROR, "temporary file opening failed\n") };
    let mut file = fs::File::from_std(reopened);
    let mut stream = body.into_data_stream();
    use futures_util::StreamExt;
    while let Some(chunk) = stream.next().await {
        match chunk {
            Ok(chunk) => if file.write_all(&chunk).await.is_err() { drop(file); let _ = fs::remove_file(&temp_path).await; return response(StatusCode::INTERNAL_SERVER_ERROR, "upload write failed\n"); },
            Err(_) => { drop(file); let _ = fs::remove_file(&temp_path).await; return response(StatusCode::BAD_REQUEST, "upload interrupted\n"); }
        }
    }
    if file.sync_all().await.is_err() { drop(file); let _ = fs::remove_file(&temp_path).await; return response(StatusCode::INTERNAL_SERVER_ERROR, "upload sync failed\n"); }
    drop(file);
    if fs::rename(&temp_path, &target).await.is_err() { let _ = fs::remove_file(&temp_path).await; return response(StatusCode::INTERNAL_SERVER_ERROR, "commit failed\n"); }
    drop(temp);
    StatusCode::CREATED.into_response()
}

async fn dav_root(State(state): State<Arc<AppState>>, method: Method, headers: HeaderMap, body: Body) -> Response { dav(State(state), method, headers, Path(String::new()), body).await }

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let addr: SocketAddr = env::var("GULUDRIVE_LISTEN").unwrap_or_else(|_| "127.0.0.1:8787".into()).parse()?;
    let auth_secret = env::var("GULUDRIVE_PASSWORD").ok().filter(|v| !v.is_empty());
    if !addr.ip().is_loopback() && auth_secret.is_none() { return Err("non-loopback service requires GULUDRIVE_PASSWORD".into()); }
    let root = PathBuf::from(env::var("GULUDRIVE_DATA_DIR").unwrap_or_else(|_| "data".into()));
    fs::create_dir_all(&root).await?;
    let state = Arc::new(AppState { root: Arc::new(root), auth_secret, allowed_host: format!("{}:{}", addr.ip(), addr.port()), allowed_origin: env::var("GULUDRIVE_ORIGIN").ok() });
    let app = Router::new().route("/api", get(status)).route("/api/status", get(status)).route("/api/file", any(preview)).route("/dav", any(dav_root)).route("/dav/{*path}", any(dav)).with_state(state).layer(TraceLayer::new_for_http());
    let listener = TcpListener::bind(addr).await?;
    eprintln!("GuluDrive Rust service listening on http://{addr}");
    axum::serve(listener, app).await?;
    Ok(())
}

async fn preview(State(state): State<Arc<AppState>>, headers: HeaderMap, method: Method, axum::extract::Query(query): axum::extract::Query<std::collections::HashMap<String,String>>) -> Response {
    if let Err(r) = authorize(&state, &headers) { return r; }
    let path = query.get("path").map(String::as_str).unwrap_or("");
    let Some(target) = safe_path(&state.root, path) else { return response(StatusCode::BAD_REQUEST, "invalid path\n") };
    file_response(target, method, headers).await
}
