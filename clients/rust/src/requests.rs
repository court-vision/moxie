//! For an axum server: times what it answers, and has it measure its hardware when a clock asks.

use std::pin::Pin;
use std::task::{Context, Poll};
use std::time::{Instant, SystemTime};

use axum::Router;
use axum::body::{Body, Bytes, HttpBody};
use axum::extract::{MatchedPath, Request};
use axum::http::{HeaderMap, Method, StatusCode, header};
use axum::middleware::{self, Next};
use axum::response::Response;
use axum::routing::{MethodRouter, post};
use http_body::{Frame, SizeHint};

use crate::container::{CPU, MEMORY, hardware};
use crate::messages::Level;
use crate::metric::{Metric, on};
use crate::queue::PROCESS;
use crate::rules::{InARow, Often};

/// The same metric in every service and language, so a page can put them side by side.
static REQUESTS: Metric = Metric::new("api.request", "A request that a service answered")
    .subject("route")
    .unit("ms")
    .alerts(&[InARow::new(
        5,
        Level::Warning,
        "A route keeps failing",
        "Look at the service's logs for that route, at the time of the last failure.",
    )])
    .often(&[Often::new(
        10,
        50,
        Level::Warning,
        "A route often fails",
        "Its page has the failed ones, with what they answered and when. The service's logs say why.",
    )]);

/// The status of a request whose caller was gone before there was an answer, as nginx has it.
const LEFT: u16 = 499;

/// Times what these routes answer, as the metric `api.request`: one point for each request, whose subject is the method and
/// the path of the route as it was written (`GET /v1/players/{player_id}`). Put it around the whole router, last.
///
/// A status under 400 is ok, one under 500 is a normal no, and any other is a failure, as a panic is and a body that breaks
/// off. A caller who left before there was an answer is a no with status 499. Left out are a path or a method that no route is
/// for, HEAD and OPTIONS, and what only asks about the service itself: /health, /ping, / and /hardware. With them goes every
/// answer 405, since axum's to a wrong method can't be told from a handler's own. An event stream is timed until its first byte,
/// since how long it stays open says nothing of how fast it was.
pub fn requests<S: Clone + Send + Sync + 'static>(routes: Router<S>) -> Router<S> {
    crate::declare(&REQUESTS);
    routes.layer(middleware::from_fn(time))
}

/// Has the service measure its hardware each time it is asked, for a clock to call:
///
/// ```
/// # let routes: axum::Router = axum::Router::new();
/// let routes = routes.route("/hardware", metrics_client::serve_hardware());
/// ```
///
/// Who asks brings the token that `start` was given, as a bearer. Until `start` nobody has the right one.
pub fn serve_hardware<S: Clone + Send + Sync + 'static>() -> MethodRouter<S> {
    crate::declare(&MEMORY);
    crate::declare(&CPU);
    post(look)
}

async fn look(headers: HeaderMap) -> StatusCode {
    if !headers.get(header::AUTHORIZATION).is_some_and(|said| PROCESS.same_token(said.as_bytes())) {
        return StatusCode::UNAUTHORIZED;
    }
    hardware();
    StatusCode::NO_CONTENT
}

async fn time(request: Request, next: Next) -> Response {
    let Some(mut timed) = Timed::of(&request) else {
        return next.run(request).await;
    };
    let response = next.run(request).await;
    if response.status() == StatusCode::METHOD_NOT_ALLOWED {
        timed.route = None; // no route is for it, and axum's own answer to that can't be told from a handler's
        return response;
    }
    let status = response.status().as_u16();
    let kind = response.headers().get(header::CONTENT_TYPE).map(|kind| kind.as_bytes());
    let stream = status < 400 && kind.is_some_and(|kind| kind.starts_with(b"text/event-stream"));
    response.map(|body| {
        let starts = (stream && !body.is_end_stream()).then_some(status);
        timed.status = if starts.is_some() { None } else { Some(status) };
        Body::new(Answer { body, timed: Some(timed), starts })
    })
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
        if matches!(*request.method(), Method::HEAD | Method::OPTIONS)
            || matches!(path, "/health" | "/ping" | "/" | "/hardware")
        {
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

/// An answer's body, which keeps its request's time until it has all gone, or until an event stream's first byte.
struct Answer {
    body: Body,
    timed: Option<Timed>,
    /// The status of an event stream that has yet to start.
    starts: Option<u16>,
}

impl HttpBody for Answer {
    type Data = Bytes;
    type Error = axum::Error;

    fn poll_frame(mut self: Pin<&mut Self>, cx: &mut Context) -> Poll<Option<Result<Frame<Bytes>, axum::Error>>> {
        let frame = Pin::new(&mut self.body).poll_frame(cx);
        let status = match &frame {
            Poll::Ready(Some(Err(_))) => Some(500),
            Poll::Ready(Some(Ok(frame))) if frame.data_ref().is_some_and(Bytes::is_empty) => None, // not a byte yet
            Poll::Ready(_) => self.starts,
            Poll::Pending => None,
        };
        if let (Some(status), Some(timed)) = (status, &mut self.timed) {
            timed.status = Some(status);
            if self.starts.take().is_some() {
                self.timed = None; // which tells of it now
            }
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
