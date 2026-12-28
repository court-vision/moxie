//! The ends an answer can come to that a caller can't bring about, so clients/cases has none of them.

#![cfg(feature = "axum")]

use std::convert::Infallible;
use std::io;

use axum::Router;
use axum::body::{Body, HttpBody, to_bytes};
use axum::http::Request;
use axum::routing::{any, get};
use metrics_client::{Outcome, Point, recording, requests};
use tokio_stream::StreamExt;
use tower::ServiceExt;

fn ask(path: &str) -> Request<Body> {
    Request::get(path).body(Body::empty()).unwrap()
}

fn said(points: &[Point]) -> Vec<(Outcome, String, String)> {
    points
        .iter()
        .map(|p| (p.outcome, p.subject.clone().unwrap(), p.labels.as_ref().unwrap()["status"].clone()))
        .collect()
}

#[tokio::test]
async fn an_answer_that_breaks_off_is_a_failure() {
    let broken = || async {
        Body::from_stream(tokio_stream::iter([Ok("the first half"), Err(io::Error::other("the database went"))]))
    };
    let slipped =
        || async { Body::from_stream(tokio_stream::iter([1, 0]).map(|n| Ok::<_, Infallible>(format!("{}", 1 / n)))) };
    let app = requests(Router::new().route("/broken", get(broken)).route("/slipped", get(slipped)));
    let heard = recording();
    let answer = app.clone().oneshot(ask("/broken")).await.unwrap();
    assert!(answer.status() == 200 && heard.points().is_empty());
    assert!(to_bytes(answer.into_body(), 1000).await.is_err());
    let answer = app.oneshot(ask("/slipped")).await.unwrap();
    assert!(tokio::spawn(to_bytes(answer.into_body(), 1000)).await.unwrap_err().is_panic());
    assert_eq!(
        said(&heard.points()),
        [(Outcome::Failed, "GET /broken".into(), "500".into()), (Outcome::Failed, "GET /slipped".into(), "500".into())]
    );
}

#[tokio::test]
async fn a_caller_who_leaves_halfway_had_an_answer() {
    let app = requests(Router::new().route("/things/{id}", get(|| async { "a thing" })));
    let heard = recording();
    let answer = app.oneshot(ask("/things/7")).await.unwrap();
    assert_eq!(answer.body().size_hint().exact(), Some(7)); // so it still has its length
    drop(answer);
    assert_eq!(said(&heard.points()), [(Outcome::Ok, "GET /things/{id}".into(), "200".into())]);
}

#[tokio::test]
async fn a_caller_writes_no_word_of_the_subject() {
    let app = requests(Router::new().route("/any/{id}", any(|| async {})));
    let heard = recording();
    for method in ["PUT", "SOMEBODY"] {
        let ask = Request::builder().method(method).uri("/any/7").body(Body::empty()).unwrap();
        to_bytes(app.clone().oneshot(ask).await.unwrap().into_body(), 1000).await.unwrap();
    }
    let ok = |subject: &str| (Outcome::Ok, subject.to_string(), "200".to_string());
    assert_eq!(said(&heard.points()), [ok("PUT /any/{id}"), ok("OTHER /any/{id}")]);
}
