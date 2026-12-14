use crate::{
    error::{Error, Result},
    storage::Storage,
};
use axum::http::{HeaderMap, HeaderValue, Method, StatusCode, header};
use base64::{Engine, engine::general_purpose::STANDARD};
use rand::{RngCore, rngs::OsRng};
use sha2::{Digest, Sha256};
use std::{
    collections::HashMap,
    sync::{Mutex, RwLock},
    time::{Duration, Instant},
};
use subtle::ConstantTimeEq;
use url::Url;

const ADMIN_USER: &str = "admin.username";
const ADMIN_HASH: &str = "admin.password_hash";
const SESSION_LIFETIME: Duration = Duration::from_secs(12 * 60 * 60);

#[derive(Clone)]
struct Administrator {
    username: String,
    hash: String,
    epoch: u64,
}

struct Session {
    epoch: u64,
    expires: Instant,
}
struct Attempts {
    start: Instant,
    count: usize,
}

pub(crate) struct Security {
    administrator: RwLock<Administrator>,
    sessions: Mutex<HashMap<String, Session>>,
    attempts: Mutex<Attempts>,
    cookie_name: String,
}

impl Security {
    pub(crate) fn load(store: &Storage) -> Result<Self> {
        let mut username = store.setting(ADMIN_USER)?.unwrap_or_default();
        let mut hash = store.setting(ADMIN_HASH)?.unwrap_or_default();
        if (!hash.is_empty() && (hash.len() != 60 || bcrypt::HashParts::from_str(&hash).is_err()))
            || (!username.is_empty() && !valid_username(&username))
        {
            return Err(Error::new(
                StatusCode::INTERNAL_SERVER_ERROR,
                "invalid_administrator_store",
            ));
        }
        if username.is_empty() || hash.is_empty() {
            username.clear();
            hash.clear();
        }
        let digest = Sha256::digest(store.root().to_string_lossy().as_bytes());
        let cookie_name = format!("guludrive_session_{}", hex(&digest[..12]));
        Ok(Self {
            administrator: RwLock::new(Administrator {
                username,
                hash,
                epoch: 1,
            }),
            sessions: Mutex::new(HashMap::new()),
            attempts: Mutex::new(Attempts {
                start: Instant::now(),
                count: 0,
            }),
            cookie_name,
        })
    }

    pub(crate) fn initialized(&self) -> Result<bool> {
        Ok(!self
            .administrator
            .read()
            .map_err(|_| Error::database())?
            .hash
            .is_empty())
    }

    pub(crate) fn username(&self) -> Result<String> {
        Ok(self
            .administrator
            .read()
            .map_err(|_| Error::database())?
            .username
            .clone())
    }

    pub(crate) fn allow_attempt(&self) -> Result<()> {
        let mut attempts = self.attempts.lock().map_err(|_| Error::database())?;
        if attempts.start.elapsed() >= Duration::from_secs(60) {
            attempts.start = Instant::now();
            attempts.count = 0;
        }
        attempts.count += 1;
        if attempts.count > 20 {
            return Err(Error::new(
                StatusCode::TOO_MANY_REQUESTS,
                "too_many_attempts",
            ));
        }
        Ok(())
    }

    async fn authenticate(&self, username: String, password: String) -> Result<Option<u64>> {
        let administrator = self
            .administrator
            .read()
            .map_err(|_| Error::database())?
            .clone();
        if administrator.hash.is_empty() || !valid_password(&password) {
            return Ok(None);
        }
        let username_matches =
            constant_equal(username.as_bytes(), administrator.username.as_bytes());
        let epoch = administrator.epoch;
        let valid = tokio::task::spawn_blocking(move || {
            bcrypt::verify(password, &administrator.hash).unwrap_or(false)
        })
        .await
        .map_err(|_| Error::database())?;
        if self
            .administrator
            .read()
            .map_err(|_| Error::database())?
            .epoch
            != epoch
        {
            return Ok(None);
        }
        Ok((valid && username_matches).then_some(epoch))
    }

    pub(crate) async fn basic(&self, headers: &HeaderMap) -> Result<()> {
        let unauthorized = || Error::new(StatusCode::UNAUTHORIZED, "authentication_required");
        let value =
            single_header(headers, header::AUTHORIZATION.as_str())?.ok_or_else(unauthorized)?;
        let encoded = value.strip_prefix("Basic ").ok_or_else(unauthorized)?;
        let decoded = STANDARD.decode(encoded).map_err(|_| unauthorized())?;
        let decoded = String::from_utf8(decoded).map_err(|_| unauthorized())?;
        let (username, password) = decoded.split_once(':').ok_or_else(unauthorized)?;
        if self
            .authenticate(username.into(), password.into())
            .await?
            .is_none()
        {
            return Err(unauthorized());
        }
        Ok(())
    }

    pub(crate) fn session(&self, headers: &HeaderMap) -> Result<()> {
        let epoch = self
            .administrator
            .read()
            .map_err(|_| Error::database())?
            .epoch;
        let token = self.cookie_token(headers);
        let mut sessions = self.sessions.lock().map_err(|_| Error::database())?;
        let now = Instant::now();
        sessions.retain(|_, session| session.expires > now && session.epoch == epoch);
        if !token.is_some_and(|token| sessions.contains_key(token)) {
            return Err(Error::new(
                StatusCode::UNAUTHORIZED,
                "authentication_required",
            ));
        }
        Ok(())
    }

    pub(crate) async fn login(
        &self,
        username: String,
        password: String,
        secure: bool,
    ) -> Result<HeaderValue> {
        self.allow_attempt()?;
        let epoch = self
            .authenticate(username, password)
            .await?
            .ok_or_else(|| Error::new(StatusCode::UNAUTHORIZED, "authentication_required"))?;
        let token = random_id(32);
        let administrator = self.administrator.read().map_err(|_| Error::database())?;
        if administrator.epoch != epoch {
            return Err(Error::new(
                StatusCode::UNAUTHORIZED,
                "authentication_required",
            ));
        }
        self.sessions.lock().map_err(|_| Error::database())?.insert(
            token.clone(),
            Session {
                epoch,
                expires: Instant::now() + SESSION_LIFETIME,
            },
        );
        Ok(self.cookie(&token, secure, false))
    }

    pub(crate) fn logout(&self, headers: &HeaderMap, secure: bool) -> Result<HeaderValue> {
        if let Some(token) = self.cookie_token(headers) {
            self.sessions
                .lock()
                .map_err(|_| Error::database())?
                .remove(token);
        }
        Ok(self.cookie("", secure, true))
    }

    pub(crate) async fn setup(
        &self,
        store: &Storage,
        username: String,
        password: String,
    ) -> Result<()> {
        if self.initialized()? {
            return Err(Error::conflict());
        }
        self.allow_attempt()?;
        if !valid_username(&username) || !valid_password(&password) {
            return Err(Error::invalid());
        }
        let hash = tokio::task::spawn_blocking(move || bcrypt::hash(password, 10))
            .await
            .map_err(|_| Error::database())?
            .map_err(|_| Error::database())?;
        let mut administrator = self.administrator.write().map_err(|_| Error::database())?;
        if !administrator.hash.is_empty() {
            return Err(Error::conflict());
        }
        store.save_settings(&[(ADMIN_USER, &username), (ADMIN_HASH, &hash)])?;
        *administrator = Administrator {
            username,
            hash,
            epoch: administrator.epoch + 1,
        };
        Ok(())
    }

    pub(crate) async fn change(
        &self,
        store: &Storage,
        current_password: String,
        username: Option<String>,
        new_password: Option<String>,
    ) -> Result<String> {
        let current = self
            .administrator
            .read()
            .map_err(|_| Error::database())?
            .clone();
        if !valid_password(&current_password)
            || username.as_ref().is_some_and(|v| !valid_username(v))
            || new_password
                .as_ref()
                .is_some_and(|v| !v.is_empty() && !valid_password(v))
            || (username.as_ref().is_none_or(|u| u == &current.username)
                && new_password.as_ref().is_none_or(String::is_empty))
        {
            return Err(Error::invalid());
        }
        if self
            .authenticate(current.username.clone(), current_password)
            .await?
            != Some(current.epoch)
        {
            return Err(Error::new(
                StatusCode::FORBIDDEN,
                "invalid_current_password",
            ));
        }
        let hash = if let Some(password) = new_password.filter(|v| !v.is_empty()) {
            tokio::task::spawn_blocking(move || bcrypt::hash(password, 10))
                .await
                .map_err(|_| Error::database())?
                .map_err(|_| Error::database())?
        } else {
            current.hash.clone()
        };
        let username = username.unwrap_or(current.username);
        let mut administrator = self.administrator.write().map_err(|_| Error::database())?;
        if administrator.epoch != current.epoch {
            return Err(Error::conflict());
        }
        store.save_settings(&[(ADMIN_USER, &username), (ADMIN_HASH, &hash)])?;
        *administrator = Administrator {
            username: username.clone(),
            hash,
            epoch: current.epoch + 1,
        };
        self.sessions.lock().map_err(|_| Error::database())?.clear();
        Ok(username)
    }

    fn cookie_token<'a>(&self, headers: &'a HeaderMap) -> Option<&'a str> {
        let mut found = None;
        for value in headers.get_all(header::COOKIE) {
            for pair in value.to_str().ok()?.split(';') {
                let Some((name, value)) = pair.trim().split_once('=') else {
                    continue;
                };
                if name == self.cookie_name {
                    if found.is_some() {
                        return None;
                    }
                    found = Some(value);
                }
            }
        }
        found
    }

    fn cookie(&self, token: &str, secure: bool, delete: bool) -> HeaderValue {
        HeaderValue::from_str(&format!(
            "{}={token}; Path=/api; HttpOnly; SameSite=Strict; Max-Age={}{}",
            self.cookie_name,
            if delete {
                0
            } else {
                SESSION_LIFETIME.as_secs()
            },
            if secure { "; Secure" } else { "" }
        ))
        .expect("session cookie is ASCII")
    }
}

use std::str::FromStr;

pub(crate) fn valid_username(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= 256
        && !value.contains(':')
        && !value.chars().any(char::is_control)
}
pub(crate) fn valid_password(value: &str) -> bool {
    !value.is_empty() && value.len() <= 72 && !value.contains(['\r', '\n', '\0'])
}

pub(crate) fn random_id(bytes: usize) -> String {
    let mut value = vec![0; bytes];
    OsRng.fill_bytes(&mut value);
    hex(&value)
}

pub(crate) fn hex(value: &[u8]) -> String {
    value.iter().map(|byte| format!("{byte:02x}")).collect()
}

pub(crate) fn constant_equal(left: &[u8], right: &[u8]) -> bool {
    Sha256::digest(left).ct_eq(&Sha256::digest(right)).into()
}

pub(crate) fn single_header<'a>(headers: &'a HeaderMap, key: &str) -> Result<Option<&'a str>> {
    let mut values = headers.get_all(key).iter();
    let value = values
        .next()
        .map(|v| v.to_str().map_err(|_| Error::invalid()))
        .transpose()?;
    if values.next().is_some() {
        return Err(Error::invalid());
    }
    Ok(value)
}

pub(crate) fn canonical_origin(value: &str) -> Result<String> {
    if value.is_empty()
        || value.chars().any(|c| c.is_whitespace() || c.is_control())
        || value.contains(['#', '%', '\\'])
    {
        return Err(Error::invalid());
    }
    let url = Url::parse(value).map_err(|_| Error::invalid())?;
    if !matches!(url.scheme(), "http" | "https")
        || url.host_str().is_none()
        || !url.username().is_empty()
        || url.password().is_some()
        || url.path() != "/"
        || url.query().is_some()
        || url.fragment().is_some()
    {
        return Err(Error::invalid());
    }
    Ok(url.origin().ascii_serialization())
}

pub(crate) fn request_origin(headers: &HeaderMap, public_origin: Option<&str>) -> Result<String> {
    let host = single_header(headers, "host")?.ok_or_else(Error::invalid)?;
    let actual = canonical_origin(&format!("http://{host}"))?;
    if let Some(public) = public_origin {
        let scheme = public.split_once("://").ok_or_else(Error::invalid)?.0;
        if canonical_origin(&format!("{scheme}://{host}"))? == public {
            return Ok(public.into());
        }
    }
    Ok(actual)
}

pub(crate) fn origin_gate(
    headers: &HeaderMap,
    public_origin: Option<&str>,
    method: &Method,
    api: bool,
) -> Result<bool> {
    let forbidden = || Error::new(StatusCode::FORBIDDEN, "origin_forbidden");
    let origin = request_origin(headers, public_origin).map_err(|_| forbidden())?;
    if headers.get_all("sec-fetch-site").iter().any(|v| {
        v.to_str()
            .is_ok_and(|v| v.trim().eq_ignore_ascii_case("cross-site"))
    }) {
        return Err(forbidden());
    }
    if let Some(actual) = single_header(headers, "origin").map_err(|_| forbidden())? {
        if canonical_origin(actual).map_err(|_| forbidden())? != origin {
            return Err(forbidden());
        }
    }
    if api
        && method != Method::GET
        && method != Method::HEAD
        && single_header(headers, "x-guludrive-request")? != Some("1")
    {
        return Err(forbidden());
    }
    Ok(origin.starts_with("https://"))
}
