use axum::{extract::State, http::{HeaderMap, StatusCode}, response::{IntoResponse, Response}, routing::{any, get}, Router};
use std::{env, net::SocketAddr, sync::Arc};
use tokio::net::TcpListener;
use tower_http::trace::TraceLayer;

#[derive(Clone)]
struct AppState {
    auth_secret: Option<String>,
    allowed_host: String,
    allowed_origin: Option<String>,
}

fn error(status: StatusCode, message: &'static str) -> Response {
    (status, message).into_response()
}

fn check_request(state: &AppState, headers: &HeaderMap) -> Result<(), Response> {
    if let Some(expected) = &state.auth_secret {
        let supplied = headers.get("authorization").and_then(|v| v.to_str().ok())
            .and_then(|v| v.strip_prefix("Bearer "));
        if supplied != Some(expected.as_str()) { return Err(error(StatusCode::UNAUTHORIZED, "authentication required\n")); }
    }
    match headers.get("host").and_then(|v| v.to_str().ok()) {
        Some(host) if host.eq_ignore_ascii_case(&state.allowed_host) => {},
        Some(_) => return Err(error(StatusCode::MISDIRECTED_REQUEST, "invalid host\n")),
        None => return Err(error(StatusCode::BAD_REQUEST, "host required\n")),
    }
    if let Some(origin) = headers.get("origin").and_then(|v| v.to_str().ok()) {
        if !state.allowed_origin.as_deref().is_some_and(|allowed| origin.eq_ignore_ascii_case(allowed)) {
            return Err(error(StatusCode::FORBIDDEN, "origin not allowed\n"));
        }
    }
    Ok(())
}

async fn status(State(state): State<Arc<AppState>>, headers: HeaderMap) -> Response {
    if let Err(response) = check_request(&state, &headers) { return response; }
    (StatusCode::OK, [("content-type", "application/json")], r#"{"version":"rust-service-0.2.0","service":"rust","dav":"pending"}"#).into_response()
}

async fn dav(State(state): State<Arc<AppState>>, headers: HeaderMap) -> Response {
    if let Err(response) = check_request(&state, &headers) { return response; }
    (StatusCode::NOT_IMPLEMENTED, [("content-type", "application/xml")], "<?xml version=\"1.0\"?><error>filesystem backend pending</error>").into_response()
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let listen = env::var("GULUDRIVE_LISTEN").unwrap_or_else(|_| "127.0.0.1:8787".into());
    let addr: SocketAddr = listen.parse()?;
    let auth_secret = env::var("GULUDRIVE_PASSWORD").ok().filter(|value| !value.is_empty());
    if !addr.ip().is_loopback() && auth_secret.is_none() {
        return Err("non-loopback service requires GULUDRIVE_PASSWORD".into());
    }
    let allowed_host = format!("{}:{}", addr.ip(), addr.port());
    let state = Arc::new(AppState { auth_secret, allowed_host, allowed_origin: env::var("GULUDRIVE_ORIGIN").ok() });
    let app = Router::new()
        .route("/api", get(status))
        .route("/api/status", get(status))
        .route("/dav", any(dav))
        .route("/dav/{*path}", any(dav))
        .with_state(state)
        .layer(TraceLayer::new_for_http());
    let listener = TcpListener::bind(addr).await?;
    eprintln!("GuluDrive Rust service listening on http://{addr}");
    axum::serve(listener, app).await?;
    Ok(())
}
