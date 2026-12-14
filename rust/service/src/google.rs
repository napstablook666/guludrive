// Photos protocol follows internal/photos/{auth,client,wire}.go.
// Portions adapted from gotohp and gpmc, Copyright (c) 2024 xob0t.
// See THIRD_PARTY_NOTICES.md for the MIT license.
use crate::{
    auth::hex,
    error::{Error, Result},
    model::{Carrier, RemoteObject, reference},
    storage::Storage,
    wire::{self, blob, device, integer, join, text},
};
use axum::http::{StatusCode, header};
use base64::{
    Engine,
    engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD},
};
use reqwest::{Client, Method, Response};
use std::{
    collections::HashMap,
    path::Path,
    sync::Arc,
    time::{Duration, Instant},
};
use tokio::sync::Mutex;
use tokio_util::io::ReaderStream;
use url::Url;

const USER_AGENT: &str = "com.google.android.apps.photos/49029607 (Linux; U; Android 9; en_US; Pixel XL; Build/PQ2A.190205.001; Cronet/127.0.6510.5) (gzip)";
const SCOPE: &str = "oauth2:openid https://www.googleapis.com/auth/mobileapps.native https://www.googleapis.com/auth/photos.native";
const PHOTOS_SIGNATURE: &str = "24bb24c05e47e0aefa68a58a766179d9b613a600";
const RPC_BASE: &str = "https://photosdata-pa.googleapis.com/6439526531001121323/";
const DOWNLOAD: &str = "https://photosdata-pa.googleapis.com/$rpc/social.frontend.photos.preparedownloaddata.v1.PhotosPrepareDownloadDataService/PhotosPrepareDownload";
const UPLOAD: &str = "https://photos.googleapis.com/data/upload/uploadmedia/interactive";

pub(crate) struct Google {
    client: Client,
    store: Arc<Storage>,
    tokens: Mutex<HashMap<String, (String, Instant)>>,
    test_origin: Option<Url>,
}

impl Google {
    pub(crate) fn new(
        store: Arc<Storage>,
        proxy: Option<&str>,
        test_origin: Option<&str>,
    ) -> Result<Self> {
        let mut builder = Client::builder()
            .redirect(reqwest::redirect::Policy::none())
            .connect_timeout(Duration::from_secs(30))
            .user_agent(USER_AGENT);
        if let Some(proxy) = proxy.filter(|p| !p.is_empty()) {
            builder = builder.proxy(reqwest::Proxy::all(proxy).map_err(|_| Error::invalid())?);
        } else {
            builder = builder.no_proxy();
        }
        let test_origin = test_origin
            .map(|value| {
                let url = Url::parse(value).map_err(|_| Error::invalid())?;
                let host = url.host_str().ok_or_else(Error::invalid)?;
                let loopback = host == "localhost"
                    || host
                        .parse::<std::net::IpAddr>()
                        .is_ok_and(|ip| ip.is_loopback());
                if !loopback
                    || !matches!(url.scheme(), "http" | "https")
                    || !url.username().is_empty()
                    || url.password().is_some()
                    || url.path() != "/"
                    || url.query().is_some()
                    || url.fragment().is_some()
                {
                    return Err(Error::invalid());
                }
                Ok(url)
            })
            .transpose()?;
        Ok(Self {
            client: builder.build().map_err(|_| Error::remote())?,
            store,
            tokens: Mutex::new(HashMap::new()),
            test_origin,
        })
    }

    fn endpoint(&self, test_path: &str, production: &str) -> Result<Url> {
        if let Some(origin) = &self.test_origin {
            origin.join(test_path).map_err(|_| Error::remote())
        } else {
            Url::parse(production).map_err(|_| Error::remote())
        }
    }

    async fn bearer(&self, account: &str) -> Result<String> {
        // Refresh is single-flight. Failed exchanges never populate the cache.
        let mut tokens = self.tokens.lock().await;
        if let Some((token, expiry)) = tokens.get(account) {
            if *expiry > Instant::now() + Duration::from_secs(30) {
                return Ok(token.clone());
            }
        }
        let credential = self
            .store
            .credentials()?
            .into_iter()
            .find(|c| c.id == account)
            .ok_or_else(|| Error::new(StatusCode::BAD_GATEWAY, "google_auth_failed"))?;
        let form = [
            ("androidId", credential.android_id.as_str()),
            ("Email", credential.email.as_str()),
            ("Token", credential.master_token.as_str()),
            ("app", "com.google.android.apps.photos"),
            ("callerPkg", "com.google.android.apps.photos"),
            ("callerSig", PHOTOS_SIGNATURE),
            ("client_sig", PHOTOS_SIGNATURE),
            ("device_country", "us"),
            ("google_play_services_version", "240913000"),
            ("lang", "en_US"),
            ("oauth2_foreground", "1"),
            ("operatorCountry", "us"),
            ("sdk_version", "33"),
            ("service", SCOPE),
            ("source", "android"),
        ];
        let response = self
            .client
            .post(self.endpoint("auth", "https://android.googleapis.com/auth")?)
            .form(&form)
            .timeout(Duration::from_secs(30))
            .send()
            .await
            .map_err(|_| Error::remote())?;
        let raw = control_body(response, 64 * 1024).await?;
        let text = std::str::from_utf8(&raw).map_err(|_| Error::remote())?;
        let values: HashMap<_, _> = text
            .lines()
            .filter_map(|line| line.split_once('='))
            .collect();
        if values.contains_key("Error") || values.get("TokenEncrypted") == Some(&"1") {
            return Err(Error::new(StatusCode::BAD_GATEWAY, "google_auth_failed"));
        }
        let token = values
            .get("Auth")
            .filter(|v| {
                !v.is_empty() && v.len() <= 16384 && v.bytes().all(|b| (33..=126).contains(&b))
            })
            .ok_or_else(|| Error::new(StatusCode::BAD_GATEWAY, "google_auth_failed"))?;
        let expiry = values
            .get("Expiry")
            .and_then(|v| v.parse::<i64>().ok())
            .filter(|v| *v > chrono::Utc::now().timestamp())
            .ok_or_else(Error::remote)?;
        let duration = Duration::from_secs((expiry - chrono::Utc::now().timestamp()).max(1) as u64);
        let expiry = Instant::now()
            .checked_add(duration)
            .ok_or_else(Error::remote)?;
        tokens.insert(account.into(), ((*token).into(), expiry));
        Ok((*token).into())
    }

    async fn rpc(
        &self,
        account: &str,
        endpoint: Url,
        body: Vec<u8>,
        mutation: bool,
    ) -> Result<Vec<u8>> {
        let token = self.bearer(account).await?;
        let response = self
            .client
            .post(endpoint)
            .bearer_auth(token)
            .header(header::CONTENT_TYPE, "application/x-protobuf")
            .header(header::ACCEPT_ENCODING, "identity")
            .header("Accept-Language", "en_US")
            .header("X-Goog-Ext-173412678-Bin", "CgcIAhClARgC")
            .header("X-Goog-Ext-174067345-Bin", "CgIIAg==")
            .body(body)
            .timeout(Duration::from_secs(120))
            .send()
            .await
            .map_err(|_| {
                if mutation {
                    Error::uncertain()
                } else {
                    Error::remote()
                }
            })?;
        let status = response.status();
        let raw = control_body(response, 4 << 20)
            .await
            .map_err(|e| mutation_error(e, status, mutation))?;
        wire::validate(&raw).map_err(|e| mutation_error(e, status, mutation))?;
        Ok(raw)
    }

    fn allowed_content(&self, url: &Url) -> bool {
        if !url.username().is_empty() || url.password().is_some() || url.fragment().is_some() {
            return false;
        }
        if self
            .test_origin
            .as_ref()
            .is_some_and(|origin| origin.origin() == url.origin())
        {
            return true;
        }
        if url.scheme() != "https" || url.port_or_known_default() != Some(443) {
            return false;
        }
        let Some(host) = url.host_str() else {
            return false;
        };
        host == "googleusercontent.com"
            || host.ends_with(".googleusercontent.com")
            || host == "photosdata-pa.googleapis.com"
            || host == "ggpht.com"
            || host.ends_with(".ggpht.com")
            || host == "photos.google.com"
    }

    async fn download_url(&self, object: &RemoteObject) -> Result<Url> {
        if !reference(&object.id)
            || !reference(&object.account_id)
            || object.size <= 0
            || object.size > 10_000_000_000
        {
            return Err(Error::corrupt());
        }
        let request = join(&[
            blob(1, &blob(1, &text(1, &object.id))),
            blob(
                2,
                &join(&[
                    blob(1, &blob(7, &blob(2, &[]))),
                    blob(
                        5,
                        &join(&[
                            blob(2, &[]),
                            blob(3, &[]),
                            blob(5, &join(&[blob(1, &[]), integer(3, 0)])),
                        ]),
                    ),
                ]),
            ),
        ]);
        let raw = self
            .rpc(
                &object.account_id,
                self.endpoint("download", DOWNLOAD)?,
                request,
                false,
            )
            .await?;
        let mut original = wire::text_at(&raw, &[1, 5, 3, 5])?;
        if original.is_empty() {
            original = wire::text_at(&raw, &[1, 5, 2, 6])?;
        }
        let url = Url::parse(&original).map_err(|_| Error::remote())?;
        if !self.allowed_content(&url) {
            return Err(Error::remote());
        }
        Ok(url)
    }

    pub(crate) async fn open_range(
        &self,
        object: &RemoteObject,
        offset: i64,
        length: i64,
    ) -> Result<Response> {
        if offset < 0 || length <= 0 || offset > object.size || length > object.size - offset {
            return Err(Error::corrupt());
        }
        let mut url = self.download_url(object).await?;
        let end = offset + length - 1;
        for redirects in 0..=3 {
            // A signed original URL receives no RPC bearer or cookie.
            let response = self
                .client
                .get(url.clone())
                .header(header::RANGE, format!("bytes={offset}-{end}"))
                .header(header::ACCEPT_ENCODING, "identity")
                .send()
                .await
                .map_err(|_| Error::remote())?;
            let status = response.status();
            if status.is_redirection() {
                if redirects == 3 {
                    return Err(Error::remote());
                }
                let location = response
                    .headers()
                    .get(header::LOCATION)
                    .and_then(|v| v.to_str().ok())
                    .ok_or_else(Error::remote)?;
                url = url.join(location).map_err(|_| Error::remote())?;
                if !self.allowed_content(&url) {
                    return Err(Error::remote());
                }
                drop(response);
                continue;
            }
            google_status(status)?;
            if response
                .headers()
                .get_all(header::CONTENT_ENCODING)
                .iter()
                .any(|v| v != "identity" && !v.as_bytes().is_empty())
            {
                return Err(Error::remote());
            }
            if status == StatusCode::PARTIAL_CONTENT {
                let expected = format!("bytes {offset}-{end}/{}", object.size);
                let mut ranges = response.headers().get_all(header::CONTENT_RANGE).iter();
                if ranges.next().and_then(|v| v.to_str().ok()) != Some(expected.as_str())
                    || ranges.next().is_some()
                    || response
                        .content_length()
                        .is_some_and(|n| n != length as u64)
                {
                    return Err(Error::remote());
                }
            } else if status != StatusCode::OK
                || offset != 0
                || response.headers().contains_key(header::CONTENT_RANGE)
                || response.content_length().is_some_and(|n| n < length as u64)
            {
                return Err(Error::remote());
            }
            return Ok(response);
        }
        Err(Error::remote())
    }

    pub(crate) async fn upload(
        &self,
        account: &str,
        filename: &str,
        path: &Path,
        carrier: &Carrier,
    ) -> Result<RemoteObject> {
        let sum = decode_sha1(&carrier.sha1)?;
        let token = self.bearer(account).await?;
        let request = join(&[
            integer(1, 2),
            integer(2, 2),
            integer(3, 1),
            integer(4, 3),
            integer(7, carrier.size as u64),
        ]);
        let response = self
            .client
            .post(self.endpoint("upload", UPLOAD)?)
            .bearer_auth(&token)
            .header(header::CONTENT_TYPE, "application/x-protobuf")
            .header("X-Upload-Content-Type", "image/bmp")
            .header("X-Goog-Hash", format!("sha1={}", STANDARD.encode(&sum)))
            .header("X-Upload-Content-Length", carrier.size.to_string())
            .body(request)
            .timeout(Duration::from_secs(120))
            .send()
            .await
            .map_err(|_| Error::remote())?;
        google_status(response.status())?;
        let upload_id = response
            .headers()
            .get("X-GUploader-UploadID")
            .and_then(|v| v.to_str().ok())
            .filter(|v| reference(v))
            .ok_or_else(Error::remote)?
            .to_owned();
        control_body(response, 4 << 20).await?;
        let mut upload = self.endpoint("upload", UPLOAD)?;
        upload
            .query_pairs_mut()
            .append_pair("upload_id", &upload_id);
        let file = tokio::fs::File::open(path).await?;
        let response = self
            .client
            .request(Method::PUT, upload)
            .bearer_auth(token)
            .header(header::CONTENT_TYPE, "image/bmp")
            .header(header::ACCEPT_ENCODING, "identity")
            .header(header::CONTENT_LENGTH, carrier.size.to_string())
            .body(reqwest::Body::wrap_stream(ReaderStream::new(file)))
            .send()
            .await
            .map_err(|_| Error::remote())?;
        let finalize = control_body(response, 4 << 20).await?;
        wire::validate_finalize(&finalize)?;
        let blueprint = join(&[
            blob(1, &finalize),
            text(2, &format!("{filename}.bmp")),
            blob(3, &sum),
            blob(
                4,
                &join(&[
                    integer(1, chrono::Utc::now().timestamp() as u64),
                    integer(2, 46_000_000),
                ]),
            ),
            integer(7, 3),
            integer(10, 1),
        ]);
        let commit = join(&[blob(1, &blueprint), blob(2, &device()), blob(3, &[1, 3])]);
        let raw = self
            .rpc(
                account,
                self.endpoint("commit", &(RPC_BASE.to_owned() + "16538846908252377752"))?,
                commit,
                true,
            )
            .await?;
        let id = wire::text_at(&raw, &[1, 3, 1]).map_err(|_| Error::uncertain())?;
        if !reference(&id) {
            return Err(Error::uncertain());
        }
        let dedup = wire::text_at(&raw, &[1, 3, 2, 21, 1])
            .ok()
            .filter(|v| reference(v))
            .unwrap_or_else(|| URL_SAFE_NO_PAD.encode(&sum));
        Ok(RemoteObject {
            id,
            account_id: account.into(),
            dedup_key: dedup,
            sha1: hex(&sum),
            size: carrier.size,
        })
    }

    pub(crate) async fn create_album(&self, name: &str, object: &RemoteObject) -> Result<String> {
        let request = join(&[
            text(1, name),
            integer(2, chrono::Utc::now().timestamp() as u64),
            integer(3, 1),
            blob(4, &blob(1, &text(1, &object.id))),
            blob(6, &[]),
            blob(7, &integer(1, 3)),
            blob(8, &device()),
        ]);
        let raw = self
            .rpc(
                &object.account_id,
                self.endpoint(
                    "create-album",
                    &(RPC_BASE.to_owned() + "8386163679468898444"),
                )?,
                request,
                true,
            )
            .await?;
        let id = wire::text_at(&raw, &[1, 1]).map_err(|_| Error::uncertain())?;
        if !reference(&id) {
            return Err(Error::uncertain());
        }
        Ok(id)
    }

    pub(crate) async fn add_to_album(&self, album: &str, object: &RemoteObject) -> Result<()> {
        let request = join(&[
            text(1, &object.id),
            text(2, album),
            blob(5, &integer(1, 2)),
            blob(6, &device()),
            integer(7, chrono::Utc::now().timestamp() as u64),
        ]);
        self.rpc(
            &object.account_id,
            self.endpoint(
                "add-to-album",
                &(RPC_BASE.to_owned() + "484917746253879292"),
            )?,
            request,
            true,
        )
        .await?;
        Ok(())
    }
}

fn decode_sha1(value: &str) -> Result<Vec<u8>> {
    if value.len() != 40 {
        return Err(Error::corrupt());
    }
    (0..40)
        .step_by(2)
        .map(|i| u8::from_str_radix(&value[i..i + 2], 16).map_err(|_| Error::corrupt()))
        .collect()
}

fn mutation_error(error: Error, status: StatusCode, mutation: bool) -> Error {
    if mutation && !(status.is_client_error() && status != StatusCode::REQUEST_TIMEOUT) {
        Error::uncertain()
    } else {
        error
    }
}

fn google_status(status: StatusCode) -> Result<()> {
    if status == StatusCode::UNAUTHORIZED || status == StatusCode::FORBIDDEN {
        return Err(Error::new(StatusCode::BAD_GATEWAY, "google_auth_failed"));
    }
    if !status.is_success() {
        return Err(Error::remote());
    }
    Ok(())
}

async fn control_body(mut response: Response, limit: usize) -> Result<Vec<u8>> {
    google_status(response.status())?;
    let mut raw = Vec::new();
    while let Some(chunk) = response.chunk().await.map_err(|_| Error::remote())? {
        if chunk.len() > limit - raw.len() {
            return Err(Error::remote());
        }
        raw.extend_from_slice(&chunk);
    }
    Ok(raw)
}

#[cfg(test)]
mod tests {
    use super::*;
    use tempfile::tempdir;

    #[test]
    fn content_redirect_policy_is_host_allowlisted() {
        let directory = tempdir().unwrap();
        let store = Arc::new(Storage::open(directory.path().to_path_buf()).unwrap());
        let google = Google::new(store, None, Some("http://127.0.0.1:1234/")).unwrap();

        assert!(
            google.allowed_content(
                &Url::parse("https://photosdata-pa.googleapis.com/object").unwrap()
            )
        );
        assert!(
            google
                .allowed_content(&Url::parse("https://lh3.googleusercontent.com/object").unwrap())
        );
        assert!(google.allowed_content(&Url::parse("http://127.0.0.1:1234/object").unwrap()));
        assert!(!google.allowed_content(&Url::parse("https://evil.example/object").unwrap()));
        assert!(
            !google.allowed_content(
                &Url::parse("http://photosdata-pa.googleapis.com/object").unwrap()
            )
        );
    }
}
