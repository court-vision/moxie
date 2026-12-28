//! Times what an axum server answers.

use std::pin::Pin;
use std::task::{Context, Poll};
use std::time::{Instant, SystemTime};

use axum::Router;
use axum::body::{Body, Bytes, HttpBody};
use axum::extract::{MatchedPath, Request};
use axum::http::{Method, StatusCode, header};
use axum::middleware::{self, Next};
use axum::response::Response;
use http_body::{Frame, SizeHint};

use crate::messages::Level;
use crate::metric::{InARow, Metric, on};

/// The same metric in every service and language, so a page can put them side by side.
static REQUESTS: Metric =
    Metric::new("api.request", "A request that a service answered").subject("route").unit("ms").alerts(&[InARow::new(
        5,
        Level::Warning,
        "A route keeps failing",
        "Look at the service's logs for that route, at the time of the last failure.",
    )]);

/// The status of a request whose caller was gone before there was an answer, as nginx has it.
const LEFT: u16 = 499;

/// Times what these routes answer, as the metric `api.request`: one point for each request, whose subject is the method and
/// the path of the route as it was written (`GET /v1/players/{player_id}`). Put it around the whole router, last.
///
/// A status under 400 is ok, one under 500 is a normal no, and any other is a failure, as a panic is and a body that breaks
/// off. A caller who left before there was an answer is a no with status 499. Left out are a path or a method that no route is
/// for, HEAD and OPTIONS, and what only asks whether the service is up: /health, /ping and /. An event stream is timed until it
/// starts, since how long it stays open says nothing of how fast it was.
pub fn requests<S: Clone + Send + Sync + 'static>(routes: Router<S>) -> Router<S> {
    crate::declare(&REQUESTS);
    routes.layer(middleware::from_fn(time))
}

async fn time(request: Request, next: Next) -> Response {
    let Some(mut timed) = Timed::of(&request) else {
        return next.run(request).await;
    };
    let response = next.run(request).await;
    let status = response.status();
    if status == StatusCode::METHOD_NOT_ALLOWED {
        timed.route = None; // no route is for it, and a method can be any word
        return response;
    }
    timed.status = Some(status.as_u16());
    let kind = response.headers().get(header::CONTENT_TYPE).map(|kind| kind.as_bytes());
    if status.as_u16() < 400 && kind.is_some_and(|kind| kind.starts_with(b"text/event-stream")) {
        return response; // which tells of it now
    }
    response.map(|body| Body::new(Answer { body, timed }))
}

/// A request that is being answered. It is told of when it is dropped, which every end comes to: the last byte has gone, the
/// caller left, or something panicked.
struct Timed {
    route: Option<String>,
    at: SystemTime,
    began: Instant,
    status: Option<u16>,
}

impl Timed {
    fn of(request: &Request) -> Option<Timed> {
        let path = request.extensions().get::<MatchedPath>()?.as_str();
        if matches!(*request.method(), Method::HEAD | Method::OPTIONS) || matches!(path, "/health" | "/ping" | "/") {
            return None;
        }
        let route = Some(format!("{} {path}", method(request)));
        Some(Timed { route, at: SystemTime::now(), began: Instant::now(), status: None })
    }
}

/// The request's own, unless it isn't one of HTTP's: a route for any method takes any word a caller sends, and a subject isn't
/// for callers to write.
fn method(request: &Request) -> &str {
    match *request.method() {
        Method::GET | Method::POST | Method::PUT | Method::PATCH | Method::DELETE | Method::CONNECT | Method::TRACE => {
            request.method().as_str()
        }
        _ => "OTHER",
    }
}

impl Drop for Timed {
    fn drop(&mut self) {
        let Some(route) = self.route.take() else { return };
        let status = match self.status {
            _ if std::thread::panicking() => 500,
            Some(status) => status,
            None => LEFT,
        };
        let more = on(route).at(self.at).took(self.began.elapsed()).label("status", status);
        match status {
            ..400 => REQUESTS.ok(more),
            400..500 => REQUESTS.refused(format!("answered {status}"), more),
            _ => REQUESTS.failed(format!("answered {status}"), more),
        }
    }
}

/// An answer's body, which keeps its request's time until it has all gone.
struct Answer {
    body: Body,
    timed: Timed,
}

impl HttpBody for Answer {
    type Data = Bytes;
    type Error = axum::Error;

    fn poll_frame(mut self: Pin<&mut Self>, cx: &mut Context) -> Poll<Option<Result<Frame<Bytes>, axum::Error>>> {
        let frame = Pin::new(&mut self.body).poll_frame(cx);
        if let Poll::Ready(Some(Err(_))) = &frame {
            self.timed.status = Some(500);
        }
        frame
    }

    fn is_end_stream(&self) -> bool {
        self.body.is_end_stream()
    }

    fn size_hint(&self) -> SizeHint {
        self.body.size_hint()
    }
}
