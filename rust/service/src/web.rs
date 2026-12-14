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
    <header>
      <p class="eyebrow">GuluDrive</p>
      <h1>Your private drive.</h1>
      <p id="message">Connecting to the local service…</p>
    </header>
    <form id="setup" hidden>
      <h2>Finish setup</h2>
      <label>Username <input name="username" autocomplete="username" required></label>
      <label>Password <input name="password" type="password" autocomplete="new-password" required></label>
      <button>Create administrator</button>
    </form>
    <form id="login" hidden>
      <h2>Sign in</h2>
      <label>Username <input name="username" autocomplete="username" required></label>
      <label>Password <input name="password" type="password" autocomplete="current-password" required></label>
      <button>Sign in</button>
    </form>
    <section id="drive" hidden>
      <div class="toolbar"><h2>Files</h2><button id="refresh" type="button">Refresh</button></div>
      <ul id="files"></ul>
    </section>
  </main>
  <script src="/assets/app.js" defer></script>
</body>
</html>
"#;

const APP_JS: &str = r#"(() => {
  const message = document.getElementById('message');
  const setup = document.getElementById('setup');
  const login = document.getElementById('login');
  const drive = document.getElementById('drive');
  const files = document.getElementById('files');
  const show = (element) => { element.hidden = false; };
  const hide = (element) => { element.hidden = true; };
  const api = async (path, options = {}) => {
    const headers = new Headers(options.headers || {});
    if (options.method && options.method !== 'GET' && options.method !== 'HEAD') {
      headers.set('X-GuluDrive-Request', '1');
    }
    if (options.body) headers.set('Content-Type', 'application/json');
    const response = await fetch(path, { ...options, headers, credentials: 'same-origin' });
    const body = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(body.code || `HTTP ${response.status}`);
    return body;
  };
  const credentials = (form) => {
    const data = new FormData(form);
    return { username: data.get('username'), "password": data.get('password') };
  };
  const showError = (error) => { message.textContent = `Request failed: ${error.message}`; };
  const loadFiles = async () => {
    const listing = await api('/api/files?path=%2F');
    files.replaceChildren();
    for (const entry of listing.entries || []) {
      const item = document.createElement('li');
      item.textContent = `${entry.isDir ? '▸' : '•'} ${entry.name}`;
      files.appendChild(item);
    }
    message.textContent = `${(listing.entries || []).length} item(s)`;
  };
  const signedIn = async () => {
    hide(setup); hide(login); show(drive);
    try { await loadFiles(); } catch (error) { showError(error); }
  };
  setup.addEventListener('submit', async (event) => {
    event.preventDefault();
    try { await api('/api/setup', { method: 'POST', body: JSON.stringify(credentials(setup)) }); hide(setup); show(login); message.textContent = 'Setup complete. Sign in to browse your drive.'; }
    catch (error) { showError(error); }
  });
  login.addEventListener('submit', async (event) => {
    event.preventDefault();
    try { await api('/api/session', { method: 'POST', body: JSON.stringify(credentials(login)) }); await signedIn(); }
    catch (error) { showError(error); }
  });
  document.getElementById('refresh').addEventListener('click', () => loadFiles().catch(showError));
  api('/api/setup').then((state) => {
    if (state.initialized) { show(login); message.textContent = 'Sign in to browse your drive.'; }
    else { show(setup); message.textContent = 'Create an administrator to begin.'; }
  }).catch(showError);
})();
"#;

const APP_CSS: &str = r#":root { color-scheme: light dark; font: 16px/1.5 system-ui, sans-serif; }
body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: #101419; color: #f4f7fa; }
main { width: min(42rem, calc(100% - 3rem)); padding: 2.5rem; border: 1px solid #34414d; border-radius: 1rem; background: #172029; box-shadow: 0 1rem 3rem #0005; }
.eyebrow { color: #71d2b0; letter-spacing: .12em; text-transform: uppercase; font-size: .8rem; font-weight: 700; }
h1 { margin: 0; letter-spacing: .02em; } h2 { margin-bottom: .8rem; }
form, section { margin-top: 2rem; } label { display: grid; gap: .35rem; margin: 1rem 0; }
input { box-sizing: border-box; width: 100%; padding: .7rem .8rem; border: 1px solid #526273; border-radius: .45rem; background: #101419; color: inherit; }
button { cursor: pointer; border: 0; border-radius: .45rem; padding: .7rem 1rem; background: #71d2b0; color: #10201c; font-weight: 700; }
.toolbar { display: flex; align-items: center; justify-content: space-between; } ul { padding-left: 1.2rem; }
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
