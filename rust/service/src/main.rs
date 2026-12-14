use axum::{extract::State, http::{HeaderMap, StatusCode}, response::IntoResponse, routing::{any, get}, Router};
use std::{env, net::SocketAddr, sync::Arc};
use tokio::net::TcpListener;
use tower_http::trace::TraceLayer;

#[derive(Clone)]
struct AppState { require_auth: bool }

async fn status(State(state): State<Arc<AppState>>) -> impl IntoResponse {
    let auth = if state.require_auth { "required" } else { "loopback" };
    (StatusCode::OK, [("content-type", "application/json")], format!(r#"{{"version":"rust-service-0.1.0","auth":"{auth}","read_path":"shared"}}"#))
}

async fn root(State(state): State<Arc<AppState>>, headers: HeaderMap) -> impl IntoResponse {
    if let Err(response) = check_request(&state, &headers, false) { return response; }
    (StatusCode::OK, "GuluDrive Rust service\n")
}

async fn dav(State(state): State<Arc<AppState>>, headers: HeaderMap) -> impl IntoResponse {
    if let Err(response) = check_request(&state, &headers, true) { return response; }
    (StatusCode::NOT_IMPLEMENTED, [("content-type", "application/xml")], "<?xml version=\"1.0\"?><error>filesystem backend pending</error>")
}

fn check_request(state: &AppState, headers: &HeaderMap, write: bool) -> Result<(), (StatusCode, &'static str)> {
    if state.require_auth && headers.get("authorization").is_none() { return Err((StatusCode::UNAUTHORIZED, "authentication required\n")); }
    if write && headers.get("origin").is_some() && headers.get("host").is_none() { return Err((StatusCode::BAD_REQUEST, "invalid host\n")); }
    Ok(())
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let listen = env::var("GULUDRIVE_LISTEN").unwrap_or_else(|_| "127.0.0.1:8787".into());
    let addr: SocketAddr = listen.parse()?;
    let require_auth = env::var("GULUDRIVE_PASSWORD").map(|v| !v.is_empty()).unwrap_or(false)
        || !addr.ip().is_loopback();
    if !addr.ip().is_loopback() && !require_auth { return Err("non-loopback service requires GULUDRIVE_PASSWORD".into()); }
    let state = Arc::new(AppState { require_auth });
    let app = Router::new()
        .route("/api", get(status))
        .route("/api/status", get(status))
        .route("/", get(root))
        .route("/dav", any(dav))
        .route("/dav/{*path}", any(dav))
        .with_state(state)
        .layer(TraceLayer::new_for_http());
    let listener = TcpListener::bind(addr).await?;
    eprintln!("GuluDrive Rust service listening on http://{addr}");
    axum::serve(listener, app).await?;
    Ok(())
}
