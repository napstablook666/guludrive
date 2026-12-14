use axum::{
    body::Body,
    extract::{OriginalUri, State},
    http::{HeaderMap, HeaderValue, Method, StatusCode, Uri, header},
    response::{IntoResponse, Response},
};
use quick_xml::{events::Event, name::ResolveResult, reader::NsReader};
use std::{sync::Arc, time::SystemTime};

use crate::{
    AppState, MAX_JSON,
    auth::{origin_gate, request_origin, single_header},
    error::{Error, Result},
    file,
    model::Entry,
    storage::normalize_path,
    upload_file,
};

const ALLOW: &str = "OPTIONS, GET, HEAD, PUT, DELETE, PROPFIND, MKCOL, COPY, MOVE";
const PROPERTIES: &[&str] = &[
    "displayname",
    "getcontentlength",
    "getlastmodified",
    "resourcetype",
    "getetag",
    "getcontenttype",
];

pub(crate) async fn handle(
    State(state): State<Arc<AppState>>,
    OriginalUri(uri): OriginalUri,
    method: Method,
    headers: HeaderMap,
    body: Body,
) -> Response {
    let result = dispatch(&state, &uri, method, &headers, body).await;
    match result {
        Ok(response) => response,
        Err(error) => {
            let mut response = error.into_response();
            if response.status() == StatusCode::UNAUTHORIZED {
                response.headers_mut().insert(
                    header::WWW_AUTHENTICATE,
                    HeaderValue::from_static("Basic realm=\"guludrive\", charset=\"UTF-8\""),
                );
            }
            if response.status() == StatusCode::METHOD_NOT_ALLOWED {
                response
                    .headers_mut()
                    .insert(header::ALLOW, HeaderValue::from_static(ALLOW));
            }
            response
        }
    }
}

async fn dispatch(
    state: &AppState,
    uri: &Uri,
    method: Method,
    headers: &HeaderMap,
    body: Body,
) -> Result<Response> {
    origin_gate(headers, state.public_origin.as_deref(), &method, false)?;
    state.security.basic(headers).await?;
    if !ALLOW.split(", ").any(|allowed| allowed == method.as_str()) {
        return Err(Error::new(
            StatusCode::METHOD_NOT_ALLOWED,
            "method_not_allowed",
        ));
    }
    if headers.contains_key("if") {
        return Err(Error::unsupported("dav_if_not_implemented"));
    }
    if method == Method::OPTIONS {
        return Ok((StatusCode::OK, [("DAV", "1"), ("Allow", ALLOW)]).into_response());
    }
    let path = mounted_path(uri.path())?;
    match method.as_str() {
        "GET" | "HEAD" => Ok(file::response(state, &path, method, headers.clone(), false).await),
        "PROPFIND" => propfind(state, &path, headers, body).await,
        "PUT" => {
            let (entry, created) = upload_file(state, &path, headers, body).await?;
            let status = if created {
                StatusCode::CREATED
            } else {
                StatusCode::NO_CONTENT
            };
            with_etag(status, &entry)
        }
        "DELETE" => {
            state.store.remove(&path, headers)?;
            Ok(StatusCode::NO_CONTENT.into_response())
        }
        "MKCOL" => {
            let raw = crate::limited_body(body, MAX_JSON).await?;
            if !raw.is_empty() {
                return Err(Error::new(
                    StatusCode::UNSUPPORTED_MEDIA_TYPE,
                    "mkcol_body_not_supported",
                ));
            }
            let entry = state.store.mkdir(&path).map_err(|error| {
                if state.store.lookup(&path).is_ok() {
                    Error::new(StatusCode::METHOD_NOT_ALLOWED, "already_exists")
                } else {
                    error
                }
            })?;
            with_etag(StatusCode::CREATED, &entry)
        }
        "COPY" | "MOVE" => {
            let destination = destination_path(state, headers)?;
            let overwrite = match single_header(headers, "overwrite")? {
                None | Some("T") => true,
                Some("F") => false,
                Some(_) => return Err(Error::invalid()),
            };
            let depth = depth(headers)?;
            let recursive = method.as_str() == "MOVE" || depth != 0;
            let (entry, created) = state.store.transfer(
                &path,
                &destination,
                method.as_str() == "MOVE",
                overwrite,
                recursive,
                headers,
            )?;
            with_etag(
                if created {
                    StatusCode::CREATED
                } else {
                    StatusCode::NO_CONTENT
                },
                &entry,
            )
        }
        _ => Err(Error::new(
            StatusCode::METHOD_NOT_ALLOWED,
            "method_not_allowed",
        )),
    }
}

fn with_etag(status: StatusCode, entry: &Entry) -> Result<Response> {
    let mut response = status.into_response();
    response.headers_mut().insert(
        header::ETAG,
        HeaderValue::from_str(&entry.etag()).map_err(|_| Error::corrupt())?,
    );
    Ok(response)
}

// OriginalUri contains the escaped path. Decode exactly once here, never again
// in Storage; a literal %2e%2e filename must stay distinct from a parent segment.
fn mounted_path(raw: &str) -> Result<String> {
    let path = percent_encoding::percent_decode_str(raw)
        .decode_utf8()
        .map_err(|_| Error::invalid())?;
    if path == "/dav" || path == "/dav/" {
        return Ok("/".into());
    }
    let tail = path.strip_prefix("/dav/").ok_or_else(Error::invalid)?;
    normalize_path(&format!("/{tail}"))
}

fn destination_path(state: &AppState, headers: &HeaderMap) -> Result<String> {
    let raw = single_header(headers, "destination")?.ok_or_else(Error::invalid)?;
    if raw.contains(['#', '?', '\\']) {
        return Err(Error::invalid());
    }
    let uri: Uri = raw.parse().map_err(|_| Error::invalid())?;
    if let Some(scheme) = uri.scheme_str() {
        let authority = uri.authority().ok_or_else(Error::invalid)?;
        if authority.as_str().contains('@') {
            return Err(Error::invalid());
        }
        let origin = crate::auth::canonical_origin(&format!("{scheme}://{authority}"))?;
        if origin != request_origin(headers, state.public_origin.as_deref())? {
            return Err(Error::invalid());
        }
    } else if uri.authority().is_some() || !raw.starts_with('/') || raw.starts_with("//") {
        return Err(Error::invalid());
    }
    mounted_path(uri.path())
}

fn depth(headers: &HeaderMap) -> Result<usize> {
    match single_header(headers, "depth")? {
        Some("0") => Ok(0),
        Some("1") => Ok(1),
        None | Some("infinity") => Ok(usize::MAX),
        Some(_) => Err(Error::invalid()),
    }
}

#[derive(Clone, PartialEq)]
struct Property {
    namespace: String,
    name: String,
}

fn requested_properties(raw: &[u8]) -> Result<(Vec<Property>, bool)> {
    if raw.is_empty() {
        return Ok((all_properties(), false));
    }
    let text = std::str::from_utf8(raw).map_err(|_| Error::invalid())?;
    let mut reader = NsReader::from_str(text);
    reader.config_mut().trim_text(true);
    let mut stack: Vec<String> = Vec::new();
    let mut requested = Vec::new();
    let mut mode = None;
    let mut root_seen = false;
    loop {
        let (namespace, event) = reader.read_resolved_event().map_err(|_| Error::invalid())?;
        let namespace = match namespace {
            ResolveResult::Bound(value) => std::str::from_utf8(value.as_ref())
                .map_err(|_| Error::invalid())?
                .to_owned(),
            ResolveResult::Unbound => String::new(),
            ResolveResult::Unknown(_) => return Err(Error::invalid()),
        };
        match event {
            Event::Start(element) | Event::Empty(element) => {
                let name = std::str::from_utf8(element.local_name().as_ref())
                    .map_err(|_| Error::invalid())?
                    .to_owned();
                let empty = text
                    .as_bytes()
                    .get(reader.buffer_position().saturating_sub(2) as usize)
                    == Some(&b'/');
                match stack.len() {
                    0 => {
                        if root_seen || name != "propfind" || namespace != "DAV:" {
                            return Err(Error::invalid());
                        }
                        root_seen = true;
                    }
                    1 => {
                        if namespace != "DAV:"
                            || !matches!(name.as_str(), "prop" | "allprop" | "propname")
                            || mode.is_some()
                        {
                            return Err(Error::invalid());
                        }
                        mode = Some(name.clone());
                    }
                    2 if stack[1] == "prop" => {
                        let property = Property {
                            namespace,
                            name: name.clone(),
                        };
                        if !requested.contains(&property) {
                            requested.push(property);
                        }
                    }
                    _ => return Err(Error::invalid()),
                }
                if !empty {
                    stack.push(name);
                }
            }
            Event::End(_) => {
                stack.pop().ok_or_else(Error::invalid)?;
            }
            Event::Text(value) if !value.as_ref().is_empty() => return Err(Error::invalid()),
            Event::DocType(_) | Event::CData(_) => return Err(Error::invalid()),
            Event::Eof => break,
            _ => {}
        }
    }
    if !root_seen || !stack.is_empty() {
        return Err(Error::invalid());
    }
    match mode.as_deref() {
        Some("prop") => Ok((requested, false)),
        Some("propname") => Ok((all_properties(), true)),
        None | Some("allprop") => Ok((all_properties(), false)),
        _ => Err(Error::invalid()),
    }
}

fn all_properties() -> Vec<Property> {
    PROPERTIES
        .iter()
        .map(|name| Property {
            namespace: "DAV:".into(),
            name: (*name).into(),
        })
        .collect()
}

async fn propfind(
    state: &AppState,
    path: &str,
    headers: &HeaderMap,
    body: Body,
) -> Result<Response> {
    let raw = crate::limited_body(body, MAX_JSON).await?;
    let (properties, names_only) = requested_properties(&raw)?;
    let entries = state.store.walk(path, depth(headers)?)?;
    let mut xml =
        String::from("<?xml version=\"1.0\" encoding=\"utf-8\"?><D:multistatus xmlns:D=\"DAV:\">");
    for entry in entries {
        xml.push_str(&format!(
            "<D:response><D:href>{}</D:href>",
            escape(&href(&entry.path, entry.is_dir))
        ));
        for known in [true, false] {
            let subset: Vec<_> = properties
                .iter()
                .filter(|property| {
                    (property.namespace == "DAV:" && PROPERTIES.contains(&property.name.as_str()))
                        == known
                })
                .collect();
            if subset.is_empty() {
                continue;
            }
            xml.push_str("<D:propstat><D:prop>");
            for property in subset {
                let value = if known && !names_only {
                    property_value(&entry, &property.name)
                } else {
                    String::new()
                };
                xml.push_str(&format!(
                    "<P:{} xmlns:P=\"{}\">{}</P:{}>",
                    property.name,
                    escape(&property.namespace),
                    value,
                    property.name
                ));
            }
            xml.push_str(if known {
                "</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>"
            } else {
                "</D:prop><D:status>HTTP/1.1 404 Not Found</D:status></D:propstat>"
            });
        }
        xml.push_str("</D:response>");
    }
    xml.push_str("</D:multistatus>");
    Ok((
        StatusCode::MULTI_STATUS,
        [(header::CONTENT_TYPE, "application/xml; charset=utf-8")],
        xml,
    )
        .into_response())
}

fn property_value(entry: &Entry, name: &str) -> String {
    match name {
        "displayname" => escape(&entry.name),
        "getcontentlength" => entry.size.to_string(),
        "getetag" => escape(&entry.etag()),
        "getcontenttype" => escape(&entry.content_type),
        "getlastmodified" => httpdate::fmt_http_date(SystemTime::from(entry.mod_time)),
        "resourcetype" if entry.is_dir => "<D:collection/>".into(),
        _ => String::new(),
    }
}

fn href(path: &str, directory: bool) -> String {
    let segments = path
        .split('/')
        .filter(|segment| !segment.is_empty())
        .map(|segment| {
            percent_encoding::utf8_percent_encode(segment, percent_encoding::NON_ALPHANUMERIC)
                .to_string()
        })
        .collect::<Vec<_>>()
        .join("/");
    let mut result = format!("/dav/{segments}");
    if directory && !result.ends_with('/') {
        result.push('/');
    }
    result
}

fn escape(value: &str) -> String {
    value
        .replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
        .replace('"', "&quot;")
        .replace('\'', "&apos;")
}
