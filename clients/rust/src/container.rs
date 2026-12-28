//! How much memory and processor a service's container takes, from the files that Linux keeps about it.

use std::fs::read_to_string;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use crate::metric::{Metric, more};
use crate::queue::PROCESS;

// The proxy hears of these with their first point, so a service whose container can't be read doesn't say that it measures them
static MEMORY: Metric =
    Metric::new("service.memory", "The memory that a service's container takes, with the files that are kept in it")
        .unit("MB");
static CPU: Metric =
    Metric::new("service.cpu", "How much of a processor's core a service's container took since the last look")
        .unit("% of a core");

/// How many seconds a look counts for: there is one in each five minutes of the clock.
const EVERY: u64 = 300;

/// The least time that says how busy the processor is. Two looks may be seconds apart, around a boundary of five minutes.
const SHORTEST: Duration = Duration::from_secs(60);

static OWN: Mutex<Container> = Mutex::new(Container { pretends: None, slot: None, took: None });

struct Container {
    /// For the player: where another container's files are, and the time there.
    pretends: Option<(PathBuf, SystemTime)>,
    /// The five minutes that the last look was in.
    slot: Option<u64>,
    /// When the processor time was last read, and what it was.
    took: Option<(SystemTime, Duration)>,
}

/// Measures how much memory and processor the service's container takes, as `service.memory` and `service.cpu`. Call it from
/// something that comes round often, such as a health check: it looks once in five minutes, and any other call does nothing.
/// `requests` calls it for every request, so a service that has that needs no call.
///
/// A container is counted once, however many processes in it say so. Where Linux keeps no such files, nothing is measured.
pub fn hardware() {
    let mut own = OWN.lock().unwrap_or_else(PoisonError::into_inner);
    let (root, now) = own.pretends.clone().unwrap_or_else(|| ("/".into(), SystemTime::now()));
    let Ok(since) = now.duration_since(UNIX_EPOCH) else { return };
    let slot = since.as_secs() / EVERY; // never one that crosses midnight UTC, and `once` counts by the day
    if own.slot == Some(slot) || !PROCESS.sends() {
        return;
    }
    own.slot = Some(slot);
    let Some(about) = read(&root, "sys/fs/cgroup/cpu.stat") else {
        return; // not Linux, or files kept another way: what there is may be about the machine it shares
    };
    let measured = || more().at(now).once(format!("{} {slot}", id()));
    if let Some(memory) = memory(&root) {
        MEMORY.ok(measured().value(memory as f64 / 1e6));
    }
    let Some(used) = line(&about, "usage_usec").map(Duration::from_micros) else { return };
    let Some((at, before)) = own.took else {
        own.took = Some((now, used));
        return;
    };
    let Some(passed) = now.duration_since(at).ok().filter(|passed| *passed >= SHORTEST) else { return };
    own.took = Some((now, used));
    if let Some(took) = used.checked_sub(before) {
        CPU.ok(measured().value(100.0 * took.as_secs_f64() / passed.as_secs_f64()));
    }
}

/// In bytes. A container that is a small machine of its own has nothing about it in the first file, and it is then the whole
/// machine's.
fn memory(root: &Path) -> Option<u64> {
    if let Some(text) = read(root, "sys/fs/cgroup/memory.current") {
        return text.trim().parse().ok();
    }
    let machine = read(root, "proc/meminfo")?;
    Some(line(&machine, "MemTotal:")?.checked_sub(line(&machine, "MemFree:")?)? * 1024)
}

fn read(root: &Path, path: &str) -> Option<String> {
    read_to_string(root.join(path)).ok().filter(|text| !text.is_empty())
}

/// The number after a word, in a file that has a word and a number on each line.
fn line(text: &str, word: &str) -> Option<u64> {
    let mut words =
        text.lines().map(str::split_whitespace).find_map(|mut words| (words.next()? == word).then_some(words))?;
    words.next()?.parse().ok()
}

/// Tells this container from another that runs the same service.
fn id() -> String {
    let given = std::env::var("RAILWAY_REPLICA_ID").ok().filter(|id| !id.is_empty());
    given.or_else(|| read(Path::new("/"), "proc/sys/kernel/hostname")).unwrap_or_default().trim().to_string()
}

pub fn pretend(root: PathBuf, now: SystemTime) {
    OWN.lock().unwrap_or_else(PoisonError::into_inner).pretends = Some((root, now));
}
