use axum::{
    Json,
    http::StatusCode,
    response::{IntoResponse, Response},
};
use serde_json::json;

#[derive(Debug)]
pub(crate) struct Error {
    pub(crate) status: StatusCode,
    pub(crate) code: &'static str,
}

impl Error {
    pub(crate) const fn new(status: StatusCode, code: &'static str) -> Self {
        Self { status, code }
    }

    pub(crate) const fn invalid() -> Self {
        Self::new(StatusCode::BAD_REQUEST, "invalid_request")
    }

    pub(crate) const fn database() -> Self {
        Self::new(StatusCode::INTERNAL_SERVER_ERROR, "database_error")
    }

    pub(crate) const fn corrupt() -> Self {
        Self::new(StatusCode::SERVICE_UNAVAILABLE, "invalid_stored_object")
    }

    pub(crate) const fn not_found() -> Self {
        Self::new(StatusCode::NOT_FOUND, "not_found")
    }

    pub(crate) const fn conflict() -> Self {
        Self::new(StatusCode::CONFLICT, "conflict")
    }

    pub(crate) const fn remote() -> Self {
        Self::new(StatusCode::BAD_GATEWAY, "remote_operation_failed")
    }

    pub(crate) const fn uncertain() -> Self {
        Self::new(StatusCode::SERVICE_UNAVAILABLE, "outcome_uncertain")
    }

    pub(crate) const fn unsupported(feature: &'static str) -> Self {
        Self::new(StatusCode::NOT_IMPLEMENTED, feature)
    }
}

impl IntoResponse for Error {
    fn into_response(self) -> Response {
        let mut response = (
            self.status,
            Json(json!({
                "error": self.status.canonical_reason().unwrap_or("Error"),
                "code": self.code,
            })),
        )
            .into_response();
        let headers = response.headers_mut();
        headers.insert(
            "cache-control",
            axum::http::HeaderValue::from_static("no-store"),
        );
        headers.insert(
            "x-content-type-options",
            axum::http::HeaderValue::from_static("nosniff"),
        );
        headers.insert(
            "referrer-policy",
            axum::http::HeaderValue::from_static("no-referrer"),
        );
        headers.insert(
            "x-frame-options",
            axum::http::HeaderValue::from_static("DENY"),
        );
        response
    }
}

impl From<rusqlite::Error> for Error {
    fn from(_: rusqlite::Error) -> Self {
        Self::database()
    }
}

impl From<std::io::Error> for Error {
    fn from(_: std::io::Error) -> Self {
        Self::new(StatusCode::INTERNAL_SERVER_ERROR, "local_io_failed")
    }
}
impl std::fmt::Display for Error {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(formatter, "{}: {}", self.status, self.code)
    }
}

impl std::error::Error for Error {}

pub(crate) type Result<T> = std::result::Result<T, Error>;
