//! How much memory and processor a service's container takes, from the files that Linux keeps about it.

use std::fs::read_to_string;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};
use std::time::{Duration, SystemTime};

use crate::metric::{Metric, more};

// The proxy hears of these with their first point, so a service whose container can't be read doesn't say that it measures them
static MEMORY: Metric =
    Metric::new("service.memory", "The memory that a service's container takes, with the files that are kept in it")
        .unit("MB");
static CPU: Metric =
    Metric::new("service.cpu", "How much of a processor's core a service's container took since the last look")
        .unit("% of a core");

static OWN: Mutex<Container> = Mutex::new(Container { pretends: None, took: None });

struct Container {
    /// For the player: where another container's files are, and the time there.
    pretends: Option<(PathBuf, SystemTime)>,
    /// When the processor time was last read, and what it was.
    took: Option<(SystemTime, Duration)>,
}

/// Measures how much memory and processor the service's container takes now, as `service.memory` and `service.cpu`. It keeps no
/// time: whoever has a clock says when. `serve_hardware` is how one asks from outside.
///
/// The first look has no `service.cpu`, since that takes two. Where Linux keeps no such files, nothing is measured.
pub fn hardware() {
    let mut own = OWN.lock().unwrap_or_else(PoisonError::into_inner);
    let (root, now) = own.pretends.clone().unwrap_or_else(|| ("/".into(), SystemTime::now()));
    let Some(about) = read(&root, "sys/fs/cgroup/cpu.stat") else {
        return; // not Linux, or files kept another way: what there is may be about the machine it shares
    };
    if let Some(memory) = memory(&root) {
        MEMORY.ok(more().at(now).value(memory as f64 / 1e6));
    }
    let Some(used) = line(&about, "usage_usec").map(Duration::from_micros) else { return };
    let Some((at, before)) = own.took.replace((now, used)) else { return };
    let passed = now.duration_since(at).unwrap_or_default().as_secs_f64();
    // None when it started again
    if let Some(took) = used.checked_sub(before).filter(|_| passed > 0.0) {
        CPU.ok(more().at(now).value(100.0 * took.as_secs_f64() / passed));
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

pub fn pretend(root: PathBuf, now: SystemTime) {
    OWN.lock().unwrap_or_else(PoisonError::into_inner).pretends = Some((root, now));
}
