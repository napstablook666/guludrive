use axum::{
    extract::Path,
    http::{header, Method, StatusCode, Uri},
    response::{IntoResponse, Response},
};

const INDEX: &str = r#"<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>GuluDrive</title>
  <link rel="stylesheet" href="/assets/app.css">
</head>
<body>
  <main id="app" aria-live="polite">
    <h1>GuluDrive</h1>
    <p>Rust service is ready. Open the desktop client to manage your drive.</p>
  </main>
  <script src="/assets/app.js" defer></script>
</body>
</html>
"#;

const APP_JS: &str = r#"(() => {
  const app = document.getElementById('app');
  fetch('/api/setup', { credentials: 'same-origin' })
    .then((response) => response.json().then((body) => ({ response, body })))
    .then(({ response, body }) => {
      if (!response.ok || typeof body.initialized !== 'boolean') return;
      const state = body.initialized ? 'Administrator sign-in is required.' : 'Finish setup to start using GuluDrive.';
      const message = document.createElement('p');
      message.textContent = state;
      app.appendChild(message);
    })
    .catch(() => {});
})();
"#;

const APP_CSS: &str = r#":root { color-scheme: light dark; font: 16px/1.5 system-ui, sans-serif; }
body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: #101419; color: #f4f7fa; }
main { width: min(38rem, calc(100% - 3rem)); padding: 2.5rem; border: 1px solid #34414d; border-radius: 1rem; background: #172029; box-shadow: 0 1rem 3rem #0005; }
h1 { margin-top: 0; letter-spacing: .02em; }
"#;

pub(crate) async fn index() -> Response {
    text(StatusCode::OK, "text/html; charset=utf-8", INDEX, "no-cache")
}

pub(crate) async fn asset(Path(path): Path<String>) -> Response {
    match path.as_str() {
        "app.js" => text(StatusCode::OK, "text/javascript; charset=utf-8", APP_JS, "public, max-age=31536000, immutable"),
        "app.css" => text(StatusCode::OK, "text/css; charset=utf-8", APP_CSS, "public, max-age=31536000, immutable"),
        _ => StatusCode::NOT_FOUND.into_response(),
    }
}

pub(crate) async fn fallback(method: Method, uri: Uri) -> Response {
    if method == Method::GET || method == Method::HEAD {
        if uri.path().starts_with("/assets/") {
            return StatusCode::NOT_FOUND.into_response();
        }
        return index().await;
    }
    let mut response = StatusCode::METHOD_NOT_ALLOWED.into_response();
    response.headers_mut().insert(header::ALLOW, header::HeaderValue::from_static("GET, HEAD"));
    response
}

fn text(status: StatusCode, content_type: &'static str, body: &'static str, cache_control: &'static str) -> Response {
    (
        status,
        [
            (header::CONTENT_TYPE, content_type),
            (header::CACHE_CONTROL, cache_control),
            (header::X_CONTENT_TYPE_OPTIONS, "nosniff"),
        ],
        body,
    )
        .into_response()
}
