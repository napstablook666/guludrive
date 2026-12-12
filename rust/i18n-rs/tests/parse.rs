use i18n_rs::port::parse;
use serde_json::json;

#[test]
fn parse_matches_go_locale_selection() {
    for (input, expected) in [
        ("en", "en"),
        ("zh", "zh"),
        ("EN", "zh"),
        ("system", "zh"),
        ("", "zh"),
    ] {
        assert_eq!(parse(input.to_owned()).unwrap(), json!(expected));
    }
}
