// Request layouts follow internal/photos/wire.go and client.go.
// Portions adapted from gotohp and gpmc, Copyright (c) 2024 xob0t.
// See THIRD_PARTY_NOTICES.md for the MIT license.
use crate::error::{Error, Result};

pub(crate) fn integer(number: u64, value: u64) -> Vec<u8> {
    let mut out = varint(number << 3);
    out.extend(varint(value));
    out
}

pub(crate) fn blob(number: u64, value: &[u8]) -> Vec<u8> {
    let mut out = varint((number << 3) | 2);
    out.extend(varint(value.len() as u64));
    out.extend(value);
    out
}

pub(crate) fn text(number: u64, value: &str) -> Vec<u8> {
    blob(number, value.as_bytes())
}

pub(crate) fn join(parts: &[Vec<u8>]) -> Vec<u8> {
    parts.concat()
}

pub(crate) fn device() -> Vec<u8> {
    join(&[text(3, "Pixel XL"), text(4, "Google"), integer(5, 28)])
}

fn varint(mut value: u64) -> Vec<u8> {
    let mut out = Vec::new();
    while value >= 128 {
        out.push(value as u8 | 128);
        value >>= 7;
    }
    out.push(value as u8);
    out
}

fn consume(raw: &mut &[u8]) -> Result<u64> {
    let mut value = 0u64;
    for shift in (0..70).step_by(7) {
        let (&byte, rest) = raw.split_first().ok_or_else(Error::remote)?;
        *raw = rest;
        if shift == 63 && byte > 1 {
            return Err(Error::remote());
        }
        value |= u64::from(byte & 127) << shift;
        if byte < 128 {
            return Ok(value);
        }
    }
    Err(Error::remote())
}

struct Field<'a> {
    number: u64,
    kind: u64,
    bytes: &'a [u8],
    value: u64,
}

fn fields(mut raw: &[u8]) -> Result<Vec<Field<'_>>> {
    let mut out = Vec::new();
    while !raw.is_empty() {
        let tag = consume(&mut raw)?;
        if tag >> 3 == 0 || tag >> 3 > 536_870_911 || out.len() >= 100_000 {
            return Err(Error::remote());
        }
        let mut field = Field {
            number: tag >> 3,
            kind: tag & 7,
            bytes: &[],
            value: 0,
        };
        let length = match field.kind {
            0 => {
                field.value = consume(&mut raw)?;
                0
            }
            1 => 8,
            2 => usize::try_from(consume(&mut raw)?).map_err(|_| Error::remote())?,
            5 => 4,
            _ => return Err(Error::remote()),
        };
        if length > raw.len() {
            return Err(Error::remote());
        }
        field.bytes = &raw[..length];
        raw = &raw[length..];
        out.push(field);
    }
    Ok(out)
}

pub(crate) fn bytes_at<'a>(mut raw: &'a [u8], path: &[u64]) -> Result<&'a [u8]> {
    for number in path {
        let mut matching = fields(raw)?.into_iter().filter(|f| f.number == *number);
        let Some(field) = matching.next() else {
            return Ok(&[]);
        };
        if field.kind != 2 || matching.next().is_some() {
            return Err(Error::remote());
        }
        raw = field.bytes;
    }
    Ok(raw)
}

pub(crate) fn text_at(raw: &[u8], path: &[u64]) -> Result<String> {
    let raw = bytes_at(raw, path)?;
    let value = std::str::from_utf8(raw).map_err(|_| Error::remote())?;
    if raw.len() > 8192 || value.chars().any(char::is_control) {
        return Err(Error::remote());
    }
    Ok(value.into())
}

pub(crate) fn validate(raw: &[u8]) -> Result<()> {
    fields(raw)?;
    Ok(())
}

pub(crate) fn validate_finalize(raw: &[u8]) -> Result<()> {
    let fields = fields(raw)?;
    let versions: Vec<_> = fields.iter().filter(|f| f.number == 1).collect();
    let objects: Vec<_> = fields.iter().filter(|f| f.number == 2).collect();
    if versions.len() != 1
        || versions[0].kind != 0
        || versions[0].value != 2
        || objects.len() != 1
        || objects[0].kind != 2
        || objects[0].bytes.is_empty()
    {
        return Err(Error::remote());
    }
    Ok(())
}
