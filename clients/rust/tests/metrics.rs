//! What only this client has. The rest is in clients/cases, for every client.

use std::time::Duration;

use metrics_client::{Check, InARow, Level, Metric, Outcome, more, on, recording};

static MOVES: Metric = Metric::new("test.move", "A move").subject("source").unit("ms").alerts(&[
    InARow::new(9, Level::Critical, "It fails", "Look.").only_for(&["pickup"]),
    InARow::new(2, Level::Warning, "It fails", "Look.").across(""), // across nothing
]);
static BOARD: Check = Check::new("test.board", "A board has enough prices", Level::Warning, "Look.").subject("board");

#[test]
fn a_test_can_listen() {
    let heard = recording();
    MOVES.ok(on("pickup").took(Duration::from_micros(1500)));
    MOVES.refused("roster is full", on("pickup").label("team", 25));
    MOVES.failed("", more().value(f64::NAN).detail(()));
    let points = heard.points();
    assert_eq!(
        points.iter().map(|p| (p.outcome, p.subject.as_deref(), p.value, p.why.as_deref())).collect::<Vec<_>>(),
        [
            (Outcome::Ok, Some("pickup"), Some(1.5), None),
            (Outcome::Refused, Some("pickup"), None, Some("roster is full")),
            (Outcome::Failed, None, None, None),
        ]
    );
    assert_eq!(points[1].labels.as_ref().unwrap()["team"], "25");
    assert_eq!(points[2].detail, None);
}

#[test]
fn a_check_hands_back_what_it_was_told() {
    let heard = recording();
    assert!(BOARD.is(true, on("points").value(300.0).why("not looked at")));
    assert!(!BOARD.is(false, on("points").value(1234567.0)));
    let points = heard.points();
    assert_eq!((points[0].outcome, points[0].why.as_deref()), (Outcome::Ok, None));
    assert_eq!((points[1].outcome, points[1].why.as_deref()), (Outcome::Failed, Some("saw 1.23457e+06")));
}

#[test]
fn what_is_said_once_has_the_id_it_has_in_every_client() {
    let heard = recording();
    MOVES.ok(more().once("24 2026-12-28"));
    MOVES.ok(more().once("24 2026-12-28"));
    MOVES.refused("", more().once("24 2026-12-28"));
    let ids: Vec<_> = heard.points().into_iter().map(|p| p.id).collect();
    assert_eq!(ids[0], "c3b577b4-68f3-567e-946b-df52e64881a0");
    assert!(ids[0] == ids[1] && ids[0] != ids[2]);
}

#[test]
fn a_time_that_cant_be_written_is_left_out() {
    let heard = recording();
    MOVES.ok(more().at(std::time::UNIX_EPOCH - Duration::from_secs(1)));
    MOVES.ok(more().at(std::time::UNIX_EPOCH + Duration::from_secs(300_000_000_000)));
    MOVES.ok(more().at(std::time::UNIX_EPOCH + Duration::from_millis(1500)));
    assert_eq!(heard.points().iter().map(|p| p.at.as_str()).collect::<Vec<_>>(), ["1970-01-01T00:00:01.500000Z"]);
}

#[test]
fn a_run_ends_as_what_it_made_does() {
    #[derive(Debug)]
    #[allow(dead_code)] // what it holds is what nobody may keep
    struct Lost(&'static str);

    let heard = recording();
    MOVES.begin(on("run")).end(&Ok::<_, Lost>(7));
    MOVES.begin(on("run")).end(&Err::<(), _>(Lost("somebody's words")));
    MOVES.begin(on("run")).end(&Err::<(), _>(vec![std::fmt::Error]));
    MOVES.begin(on("run")).end(&Err::<(), _>((Lost("somebody's words"), [std::fmt::Error; 2])));
    MOVES.begin(on("run")).end(&Err::<(), Box<dyn std::error::Error>>(Box::new(std::fmt::Error)));
    drop(MOVES.begin(on("run")));
    let broke = std::panic::catch_unwind(|| {
        let _run = MOVES.begin(on("run"));
        panic!("somebody's words");
    });
    assert!(broke.is_err());
    let points: Vec<_> = heard.points().into_iter().filter(|p| p.subject.as_deref() == Some("run")).collect();
    assert_eq!(
        points.iter().map(|p| (p.outcome, p.why.as_deref())).collect::<Vec<_>>(),
        [
            (Outcome::Ok, None),
            (Outcome::Failed, Some("Lost")),
            (Outcome::Failed, Some("Vec<Error>")),
            (Outcome::Failed, Some("(Lost, [Error; 2])")),
            (Outcome::Failed, Some("Box<dyn Error>")),
            (Outcome::Failed, Some("it ended without a word")),
            (Outcome::Failed, Some("it panicked")),
        ]
    );
    assert!(points.iter().all(|p| p.value.is_some_and(|took| (0.0..5000.0).contains(&took))));
}
