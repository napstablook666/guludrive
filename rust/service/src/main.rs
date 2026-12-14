use axum::{
    body::Body,
    extract::{Path, State},
    http::{header, HeaderMap, HeaderValue, Method, StatusCode},
    response::{IntoResponse, Response},
    routing::{any, get},
    Router,
};
use std::{env, net::SocketAddr, path::{Path as FsPath, PathBuf}, sync::Arc};
use tokio::{fs, io::{AsyncReadExt, AsyncSeekExt}, net::TcpListener};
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
        if part.is_empty() || part == "." || part == ".." || part.contains('\\') { continue; }
        result.push(part);
    }
    Some(result)
}

async fn status(State(state): State<Arc<AppState>>, headers: HeaderMap) -> Response {
    if let Err(r) = authorize(&state, &headers) { return r; }
    (StatusCode::OK, [(header::CONTENT_TYPE, "application/json")],
        r#"{"version":"rust-service-0.3.0","service":"rust","dav":"ready","preview":"shared-file-reader"}"#).into_response()
}

async fn propfind(path: PathBuf) -> Response {
    let meta = match fs::metadata(&path).await { Ok(m) => m, Err(_) => return response(StatusCode::NOT_FOUND, "not found\n") };
    let name = path.file_name().and_then(|n| n.to_str()).unwrap_or("");
    let size = if meta.is_file() { meta.len().to_string() } else { "0".into() };
    let xml = format!("<?xml version=\"1.0\" encoding=\"utf-8\"?><D:multistatus xmlns:D=\"DAV:\"><D:response><D:href>{}</D:href><D:propstat><D:prop><D:displayname>{}</D:displayname><D:getcontentlength>{}</D:getcontentlength><D:resourcetype>{}</D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>", name, name, size, if meta.is_dir() { "<D:collection/>" } else { "" });
    (StatusCode::MULTI_STATUS, [(header::CONTENT_TYPE, "application/xml; charset=utf-8")], xml).into_response()
}

async fn file_response(path: PathBuf, method: Method, headers: HeaderMap) -> Response {
    let meta = match fs::metadata(&path).await { Ok(m) if m.is_file() => m, _ => return response(StatusCode::NOT_FOUND, "not found\n") };
    let total = meta.len();
    let (start, end) = match headers.get(header::RANGE).and_then(|v| v.to_str().ok()) {
        Some(value) if value.starts_with("bytes=") => {
            let raw = value.trim_start_matches("bytes=").split(',').next().unwrap_or("");
            let mut parts = raw.split('-');
            let a = parts.next().and_then(|v| v.parse::<u64>().ok());
            let b = parts.next().and_then(|v| if v.is_empty() { None } else { v.parse().ok() });
            match (a, b) { (Some(a), Some(b)) if a <= b && a < total => (a, b.min(total - 1)), (Some(a), None) if a < total => (a, total - 1), _ => return (StatusCode::RANGE_NOT_SATISFIABLE, [(header::CONTENT_RANGE, format!("bytes */{total}"))], "").into_response() }
        }
        _ => (0, total.saturating_sub(1)),
    };
    let length = end.saturating_sub(start).saturating_add(1);
    let mut file = match fs::File::open(&path).await { Ok(f) => f, Err(_) => return response(StatusCode::NOT_FOUND, "not found\n") };
    if file.seek(std::io::SeekFrom::Start(start)).await.is_err() { return response(StatusCode::INTERNAL_SERVER_ERROR, "seek failed\n"); }
    let mut data = vec![0; length as usize];
    if file.read_exact(&mut data).await.is_err() { return response(StatusCode::INTERNAL_SERVER_ERROR, "read failed\n"); }
    let mut out = Response::new(if method == Method::HEAD { Body::empty() } else { Body::from(data) });
    *out.status_mut() = if start == 0 && end + 1 == total { StatusCode::OK } else { StatusCode::PARTIAL_CONTENT };
    out.headers_mut().insert(header::CONTENT_LENGTH, HeaderValue::from_str(&length.to_string()).unwrap());
    out.headers_mut().insert(header::ACCEPT_RANGES, HeaderValue::from_static("bytes"));
    if start != 0 || end + 1 != total { out.headers_mut().insert(header::CONTENT_RANGE, HeaderValue::from_str(&format!("bytes {start}-{end}/{total}")).unwrap()); }
    out.headers_mut().insert(header::CONTENT_TYPE, HeaderValue::from_static("application/octet-stream"));
    out
}

async fn dav(State(state): State<Arc<AppState>>, method: Method, headers: HeaderMap, Path(path): Path<String>, body: Body) -> Response {
    if let Err(r) = authorize(&state, &headers) { return r; }
    let Some(target) = safe_path(&state.root, &path) else { return response(StatusCode::BAD_REQUEST, "invalid path\n") };
    if method.as_str() == "PROPFIND" { return propfind(target).await; }
    match method {
        Method::GET | Method::HEAD => file_response(target, method, headers).await,

        Method::PUT => {
            let temp = target.with_extension("guludrive-uploading");
            if let Some(parent) = temp.parent() { let _ = fs::create_dir_all(parent).await; }
            let bytes = match axum::body::to_bytes(body, 256 * 1024 * 1024).await { Ok(b) => b, Err(_) => return response(StatusCode::PAYLOAD_TOO_LARGE, "upload too large\n") };
            if fs::write(&temp, bytes).await.is_err() || fs::rename(&temp, &target).await.is_err() { let _ = fs::remove_file(&temp).await; return response(StatusCode::INTERNAL_SERVER_ERROR, "commit failed\n"); }
            StatusCode::CREATED.into_response()
        }
        _ => response(StatusCode::METHOD_NOT_ALLOWED, "method not supported\n"),
    }
}
async fn dav_root(State(state): State<Arc<AppState>>, method: Method, headers: HeaderMap, body: Body) -> Response {
    dav(State(state), method, headers, Path(String::new()), body).await
}


#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let addr: SocketAddr = env::var("GULUDRIVE_LISTEN").unwrap_or_else(|_| "127.0.0.1:8787".into()).parse()?;
    let auth_secret = env::var("GULUDRIVE_PASSWORD").ok().filter(|v| !v.is_empty());
    if !addr.ip().is_loopback() && auth_secret.is_none() { return Err("non-loopback service requires GULUDRIVE_PASSWORD".into()); }
    let root = PathBuf::from(env::var("GULUDRIVE_DATA_DIR").unwrap_or_else(|_| "data".into()));
    fs::create_dir_all(&root).await?;
    let state = Arc::new(AppState { root: Arc::new(root), auth_secret, allowed_host: format!("{}:{}", addr.ip(), addr.port()), allowed_origin: env::var("GULUDRIVE_ORIGIN").ok() });
    let app = Router::new().route("/api", get(status)).route("/api/status", get(status)).route("/dav", any(dav_root)).route("/dav/{*path}", any(dav)).with_state(state).layer(TraceLayer::new_for_http());
    let listener = TcpListener::bind(addr).await?;
    eprintln!("GuluDrive Rust service listening on http://{addr}");
    axum::serve(listener, app).await?;
    Ok(())
}
