use axum::{
    body::Body,
    extract::Path,
    http::{HeaderValue, Method, StatusCode, Uri, header},
    response::{IntoResponse, Response},
};
use rust_embed::RustEmbed;

#[derive(RustEmbed)]
#[folder = "../../internal/webui/dist/"]
struct WebAssets;

pub(crate) async fn index() -> Response {
    embedded("index.html")
}

pub(crate) async fn asset(Path(path): Path<String>) -> Response {
    embedded(&format!("assets/{path}"))
}

pub(crate) async fn fallback(method: Method, uri: Uri) -> Response {
    if method != Method::GET && method != Method::HEAD {
        let mut response = StatusCode::METHOD_NOT_ALLOWED.into_response();
        response
            .headers_mut()
            .insert(header::ALLOW, HeaderValue::from_static("GET, HEAD"));
        return response;
    }

    let path = uri.path().trim_start_matches('/');
    if path.is_empty() {
        return index().await;
    }
    if let Some(response) = embedded_if_present(path) {
        return response;
    }
    if path.starts_with("assets/") || std::path::Path::new(path).extension().is_some() {
        return StatusCode::NOT_FOUND.into_response();
    }
    index().await
}

fn embedded(path: &str) -> Response {
    embedded_if_present(path).unwrap_or_else(|| StatusCode::NOT_FOUND.into_response())
}

fn embedded_if_present(path: &str) -> Option<Response> {
    let asset = WebAssets::get(path)?;
    let data = asset.data.into_owned();
    let content_type = mime_guess::from_path(path)
        .first_or_octet_stream()
        .to_string();
    let cache_control = if path == "index.html" {
        "no-cache"
    } else if path.starts_with("assets/") {
        "public, max-age=31536000, immutable"
    } else {
        "no-cache"
    };

    let length = data.len();
    let mut response = Response::new(Body::from(data));
    *response.status_mut() = StatusCode::OK;
    let headers = response.headers_mut();
    headers.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_str(&content_type).ok()?,
    );
    headers.insert(
        header::CONTENT_LENGTH,
        HeaderValue::from_str(&length.to_string()).ok()?,
    );
    headers.insert(
        header::CACHE_CONTROL,
        HeaderValue::from_static(cache_control),
    );
    headers.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
    Some(response)
}
