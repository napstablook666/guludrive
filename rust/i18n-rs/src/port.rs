//! The Rust port of `ui/i18n/`.
//!
//! Replace each `unimplemented!` with the port of the source function. Return `Err` where
//! the source throws or raises: the caller gets an error there too. After changing a
//! signature, run `rust-anything refresh` to regenerate the bindings. `rust-anything diff` checks
//! behavior against what the source recorded.

#![forbid(unsafe_code)]

/// Port of `Parse` (`ui/i18n/i18n.go:22`).
pub fn parse(s: String) -> Result<serde_json::Value, String> {
    let locale = if s == "en" { "en" } else { "zh" };
    Ok(serde_json::Value::String(locale.to_owned()))
}
