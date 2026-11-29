"""Fault-tolerant playback (contract § 3.3).

A session moves audio through four stages, each in its own thread:

    fetch ──▶ feed ──▶ decode ──▶ output
    (cluster)   (in order)  (ffmpeg)   (clock)

- **Fetch.** Reads segments through ``Cluster.get_traced`` in parallel, as
  many as cover ``buffer_seconds`` of audio ahead of the playback position
  (decision «Cuánto audio se pide por adelantado»). That window is also the
  backpressure: no more reads are in flight than it covers. A segment that no
  replica serves is retried with exponential backoff and jitter until
  ``give_up_seconds`` pass; one that does not exist anywhere (``NotFound``)
  ends the session at once, since waiting cannot bring it back (decision «Qué
  hace el reproductor cuando una lectura falla»).
- **Feed.** Writes the initial segment and then each segment, strictly in
  order, to ffmpeg's stdin. A segment is never skipped.
- **Decode.** ffmpeg turns the fMP4 stream into 16-bit stereo PCM at 48 kHz;
  a reader thread collects it.
- **Output.** A clock asks for samples at the real rate: the sound card
  (``SoundDeviceOutput``) or the monotonic clock (``HeadlessOutput``). A
  **stall** is the moment it asks and there are none. Playback then pauses,
  without skipping, and resumes by itself when audio arrives.

Every event goes to the session's list and to its subscribers, in order, from
one dispatcher thread, so a slow subscriber never delays the audio.
"""

from __future__ import annotations

import bisect
import hashlib
import logging
import math
import os
import queue
import random
import subprocess
import threading
import time
from collections.abc import Callable
from concurrent.futures import ThreadPoolExecutor
from dataclasses import asdict, dataclass, field
from typing import Protocol

from dtn.cluster import Cluster, ReadTrace
from dtn.errors import DtnError, NotFound, Unavailable
from dtn.media import FFMPEG
from dtn.objects import Manifest

log = logging.getLogger("dtn.playback")

SAMPLE_RATE = 48_000
CHANNELS = 2
FRAME_BYTES = 2 * CHANNELS  # 16-bit samples
BLOCK_FRAMES = 960  # 20 ms: how much the output asks for at a time

# The timing of retries and of the end of a stall comes from the configuration
# (DTN_READ_ATTEMPT_SECONDS, DTN_RETRY_FIRST_MS, DTN_RETRY_MAX_MS,
# DTN_RESUME_SECONDS; principle P6), through PlaybackSession's arguments.


# ---------------------------------------------------------------------------
# Events and summary


@dataclass(frozen=True)
class PlaybackEvent:
    """``kind`` is one of started, segment_received, source_switch,
    stall_start, stall_end, paused, resumed, finished, failed or stopped. ``t`` is seconds since the session began, on
    the monotonic clock; ``segment`` is the 0-based index in the manifest."""

    kind: str
    t: float
    segment: int | None
    op_id: str
    data: dict = field(default_factory=dict)

    def as_dict(self) -> dict:
        return {"event": self.kind, "t": round(self.t, 3), "segment": self.segment, "op_id": self.op_id, **self.data}


@dataclass
class PlaybackSummary:
    track_id: str
    op_id: str
    outcome: str  # "finished", "failed" or "stopped"
    withdrawal_checked: bool
    time_to_start: float | None
    stalls: int
    stall_seconds: float
    source_switches: int
    segments_by_store: dict[str, int]
    segments_delivered: int
    segments_total: int
    error: str | None = None  # class of the error that ended a failed session
    message: str | None = None

    def as_dict(self) -> dict:
        d = asdict(self)
        d["stall_seconds"] = round(self.stall_seconds, 3)
        if self.time_to_start is not None:
            d["time_to_start"] = round(self.time_to_start, 3)
        return d


# ---------------------------------------------------------------------------
# Audio outputs


Pull = Callable[[int], bytes]
"""Called by an output with a number of frames; returns exactly that many."""


class AudioOutput(Protocol):
    def start(self, pull: Pull) -> None:
        """Start asking ``pull`` for samples at the real rate."""

    def close(self) -> None:
        """Stop asking and release the device."""


class HeadlessOutput:
    """The same clock as the sound card, without sound: every 20 ms of audio it
    asks for 20 ms of samples and discards them. ``speed`` > 1 runs the clock
    faster, only to shorten tests."""

    def __init__(self, *, speed: float = 1.0):
        self._speed = speed
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None

    def start(self, pull: Pull) -> None:
        period = BLOCK_FRAMES / SAMPLE_RATE / self._speed

        def run():
            due = time.monotonic()
            while not self._stop.is_set():
                pull(BLOCK_FRAMES)
                due += period
                # Absolute schedule: a late wake-up does not slow the clock down.
                self._stop.wait(max(0.0, due - time.monotonic()))

        self._thread = threading.Thread(target=run, name="headless-output", daemon=True)
        self._thread.start()

    def close(self) -> None:
        self._stop.set()
        if self._thread is not None and self._thread is not threading.current_thread():
            self._thread.join(timeout=1)


class SoundDeviceOutput:
    """The sound card, through ``sounddevice`` (PortAudio). The card's own
    clock asks for samples; its callback must never block."""

    def __init__(self):
        try:
            import sounddevice
        except (ImportError, OSError) as exc:
            raise Unavailable(
                f"no audio output ({exc}); install PortAudio (apt install libportaudio2) or use --headless"
            ) from None
        self._sd = sounddevice
        self._stream = None
        self._closed = False
        # start() runs in its own thread and close() in another; a session can
        # end before the card opens, and then the card must not open at all.
        self._lock = threading.Lock()

    def start(self, pull: Pull) -> None:
        def callback(outdata, frames, _time, _status):
            outdata[:] = pull(frames)

        with self._lock:
            if self._closed:
                return
            stream = self._sd.RawOutputStream(
                samplerate=SAMPLE_RATE, channels=CHANNELS, dtype="int16", blocksize=BLOCK_FRAMES, callback=callback
            )
            try:
                stream.start()
            except BaseException:
                stream.close()
                raise
            self._stream = stream

    def close(self) -> None:
        with self._lock:
            self._closed = True
            stream, self._stream = self._stream, None
        if stream is not None:
            stream.stop()
            stream.close()


# ---------------------------------------------------------------------------
# The session


class PlaybackSession:
    """One playback of one track. Create it with ``Client.open_playback``,
    subscribe, then ``start()`` and ``wait()``."""

    def __init__(
        self,
        cluster: Cluster,
        track_id: str,
        manifest: Manifest,
        *,
        op_id: str,
        withdrawal_checked: bool,
        output: AudioOutput,
        buffer_seconds: float,
        preroll_seconds: float,
        give_up_seconds: float,
        read_attempt_seconds: float = 5.0,
        retry_first_ms: float = 100,
        retry_max_ms: float = 2000,
        resume_seconds: float = 0.5,
        started_at: float,
    ):
        self.track_id = track_id
        self.manifest = manifest
        self.op_id = op_id
        self.withdrawal_checked = withdrawal_checked
        self._cluster = cluster
        self._output = output
        self._buffer_ms = buffer_seconds * 1000
        self._preroll_frames = int(preroll_seconds * SAMPLE_RATE)
        self._give_up = give_up_seconds
        self._attempt_seconds = read_attempt_seconds  # DTN_READ_ATTEMPT_SECONDS
        self._retry_first = retry_first_ms / 1000  # DTN_RETRY_FIRST_MS
        self._retry_max = retry_max_ms / 1000  # DTN_RETRY_MAX_MS
        self._resume_bytes = int(resume_seconds * SAMPLE_RATE) * FRAME_BYTES  # DTN_RESUME_SECONDS
        self._t0 = started_at

        segments = manifest.segments
        self._starts_ms = [0]
        for s in segments:
            self._starts_ms.append(self._starts_ms[-1] + s.duration_ms)

        # Fetch → feed
        self._cond = threading.Condition()
        self._fetched: dict[int, bytes] = {}
        self._next_to_request = 0
        self._next_to_feed = 0
        self._played_frames = 0
        # Decode → output
        self._pcm = bytearray()
        self._decoder_done = False
        # Output state (under _cond)
        self._playing = False
        self._stalled_at: float | None = None

        self._events: list[PlaybackEvent] = []
        self._subscribers: list[Callable[[PlaybackEvent], None]] = []
        self._event_queue: queue.Queue = queue.Queue()
        self._events_lock = threading.Lock()

        self._stop = threading.Event()
        self._done = threading.Event()
        self._outcome: str | None = None
        self._error: DtnError | None = None
        self._time_to_start: float | None = None
        self._stalls = 0
        self._stall_seconds = 0.0
        self._paused = False
        self._stall_carry: float | None = None  # a stall interrupted by a pause: seconds it had lasted
        self._switches = 0
        self._by_store: dict[str, int] = {}
        self._delivered: list[str] = []
        self._digest = hashlib.sha256()
        self._decoder: subprocess.Popen | None = None
        self._dispatcher = threading.Thread(target=self._dispatch, name="playback-events", daemon=True)
        self._started = False

    # --- public ------------------------------------------------------------

    def subscribe(self, callback: Callable[[PlaybackEvent], None]) -> Callable[[], None]:
        """Call ``callback`` with every future event, in order, from one thread.
        Returns a function that cancels the subscription."""
        with self._events_lock:
            self._subscribers.append(callback)

        def unsubscribe():
            with self._events_lock:
                if callback in self._subscribers:
                    self._subscribers.remove(callback)

        return unsubscribe

    @property
    def events(self) -> list[PlaybackEvent]:
        with self._events_lock:
            return list(self._events)

    def start(self) -> None:
        if self._started:
            raise RuntimeError("a playback session starts once")
        self._started = True
        self._dispatcher.start()
        self._decoder = subprocess.Popen(
            [FFMPEG, "-nostdin", "-hide_banner", "-loglevel", "error", "-f", "mp4", "-i", "pipe:0",
             "-f", "s16le", "-ac", str(CHANNELS), "-ar", str(SAMPLE_RATE), "pipe:1"],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, bufsize=0,
        )
        for target, name in ((self._fetch_loop, "playback-fetch"), (self._feed_loop, "playback-feed"),
                             (self._read_pcm, "playback-decode")):
            threading.Thread(target=target, name=name, daemon=True).start()
        log.info("play start op=%s track=%s segments=%d withdrawal_checked=%s", self.op_id, self.track_id,
                 len(self.manifest.segments), self.withdrawal_checked)

    def stop(self) -> None:
        """Stop the session at once. Ends with ``stopped`` unless it already ended."""
        self._end("stopped")

    def pause(self) -> bool:
        """Freeze playback where it is: the output gets silence and the position
        does not move. Fetching goes on up to the usual buffer ahead of the
        position, so resuming needs no wait. A stall in progress is suspended:
        paused time is not stall time. Returns False if there was nothing to do
        (already paused, or ended)."""
        with self._cond:
            if self._outcome is not None or self._paused:
                return False
            self._paused = True
            if self._stalled_at is not None:
                self._stall_carry = time.monotonic() - self._stalled_at
                self._stalled_at = None
            self._emit("paused", self._current_segment(), position=round(self._played_frames / SAMPLE_RATE, 3))
            return True

    def resume(self) -> bool:
        """Continue after ``pause``. A suspended stall continues as the same
        stall. Returns False if it was not paused, or the session ended."""
        with self._cond:
            if self._outcome is not None or not self._paused:
                return False
            self._paused = False
            if self._stall_carry is not None:
                self._stalled_at = time.monotonic() - self._stall_carry
                self._stall_carry = None
            self._emit("resumed", self._current_segment(), position=round(self._played_frames / SAMPLE_RATE, 3))
            return True

    def wait(self, timeout: float | None = None) -> PlaybackSummary:
        """Block until the session ends; return its summary."""
        if not self._done.wait(timeout):
            raise TimeoutError("playback still running")
        if self._dispatcher.is_alive():
            self._event_queue.join()  # every event delivered to subscribers
        return self.summary()

    def summary(self) -> PlaybackSummary:
        with self._cond:
            stall_seconds = self._stall_seconds
            if self._stalled_at is not None:
                stall_seconds += time.monotonic() - self._stalled_at
            if self._stall_carry is not None:
                stall_seconds += self._stall_carry
            return PlaybackSummary(
                track_id=self.track_id,
                op_id=self.op_id,
                outcome=self._outcome or "playing",
                withdrawal_checked=self.withdrawal_checked,
                time_to_start=self._time_to_start,
                stalls=self._stalls,
                stall_seconds=stall_seconds,
                source_switches=self._switches,
                segments_by_store=dict(sorted(self._by_store.items())),
                segments_delivered=len(self._delivered),
                segments_total=len(self.manifest.segments),
                error=type(self._error).__name__ if self._error else None,
                message=self._error.message if self._error else None,
            )

    def status(self) -> dict:
        """Where playback is now: position, audio buffered ahead and state.

        ``buffered_seconds`` counts the audio received, contiguous from the
        playback position: decoded and not played yet, plus segments fetched
        and waiting for the decoder.
        """
        with self._cond:
            position = self._played_frames / SAMPLE_RATE
            fed_end = self._starts_ms[self._next_to_feed] / 1000
            waiting = self._next_to_feed
            while waiting in self._fetched:
                waiting += 1
            received_end = self._starts_ms[waiting] / 1000
            if self._outcome is not None:
                state = self._outcome
            elif self._paused:
                state = "paused"
            elif self._stalled_at is not None:
                state = "stalled"
            elif self._playing:
                state = "playing"
            else:
                state = "buffering"
            return {
                "state": state,
                "position_seconds": round(position, 3),
                "buffered_seconds": round(max(fed_end, received_end) - position, 3),
                "duration_seconds": self.manifest.duration_ms / 1000,
                "requested_segments": self._next_to_request,
                "segments_total": len(self.manifest.segments),
            }

    def request_time(self, index: int) -> float:
        """Playback position, in seconds, at which segment ``index`` is requested."""
        return max(0.0, (self._starts_ms[index] - self._buffer_ms) / 1000)

    @property
    def delivered_digest(self) -> str:
        """SHA-256 of every byte given to the decoder: initial segment, then the segments in order."""
        return self._digest.hexdigest()

    # --- events --------------------------------------------------------------

    def _now(self) -> float:
        return time.monotonic() - self._t0

    def _emit(self, kind: str, segment: int | None = None, **data) -> None:
        # Several threads emit (fetch workers, decoder, the sound card's
        # callback): taking the time and queueing under one lock keeps the
        # events in time order for every subscriber.
        with self._events_lock:
            event = PlaybackEvent(kind, self._now(), segment, self.op_id, data)
            self._events.append(event)
            # No logging here: _emit also runs inside the sound card's callback,
            # which must never wait on I/O. The dispatcher logs each event.
            self._event_queue.put(event)

    def _dispatch(self) -> None:
        while True:
            event = self._event_queue.get()
            try:
                if event is None:
                    return
                log.info("play op=%s event=%s segment=%s %s", self.op_id, event.kind, event.segment, event.data)
                with self._events_lock:
                    subscribers = list(self._subscribers)
                for callback in subscribers:
                    try:
                        callback(event)
                    except Exception:  # noqa: BLE001 - a broken subscriber must not stop playback
                        log.exception("op=%s playback subscriber failed", self.op_id)
            finally:
                self._event_queue.task_done()

    # --- fetch -----------------------------------------------------------------

    def _fetch_loop(self) -> None:
        segments = self.manifest.segments
        # Enough workers for every read the window allows at once.
        shortest = max(1, min(s.duration_ms for s in segments))
        workers = min(len(segments), math.ceil(self._buffer_ms / shortest) + 1)
        with ThreadPoolExecutor(max_workers=workers, thread_name_prefix="playback-read") as pool:
            while not self._stop.is_set():
                with self._cond:
                    position_ms = self._played_frames * 1000 / SAMPLE_RATE
                    # Request every segment that starts inside the window.
                    while (self._next_to_request < len(segments)
                           and self._starts_ms[self._next_to_request] < position_ms + self._buffer_ms):
                        pool.submit(self._read_segment, self._next_to_request)
                        self._next_to_request += 1
                    if self._next_to_request == len(segments):
                        return
                    self._cond.wait(timeout=0.1)
            pool.shutdown(wait=False, cancel_futures=True)

    def _read_segment(self, index: int) -> None:
        requested = time.monotonic()
        got = self._read_with_retries(self.manifest.segments[index].id, f"segment {index}", index)
        if got is None:
            return
        data, trace = got
        with self._cond:
            self._by_store[trace.store] = self._by_store.get(trace.store, 0) + 1
            self._fetched[index] = data
            self._cond.notify_all()
        # Which store served each segment, and how long it took counting retries:
        # the panel draws it, and experiments need no instrumentation to know it.
        self._emit("segment_received", index, store=trace.store,
                   wait_ms=round((time.monotonic() - requested) * 1000, 1))

    def _read_with_retries(self, obj_id: str, what: str, index: int | None) -> tuple[bytes, ReadTrace] | None:
        """Read one object for playback, or end the session and return None.

        Every replica is tried by ``get_traced``. If none serves it, retry
        with exponential backoff and jitter until ``give_up_seconds`` pass.
        ``NotFound`` means no store has it: waiting cannot fix that.
        """
        give_up_at = time.monotonic() + self._give_up
        attempt = 0
        while not self._stop.is_set():
            deadline = min(give_up_at, time.monotonic() + self._attempt_seconds)
            try:
                data, trace = self._cluster.get_traced(obj_id, deadline=deadline, op_id=self.op_id)
            except NotFound:
                self._fail(NotFound(f"{what} ({obj_id}) is lost: no store has it", op_id=self.op_id))
                return None
            except Unavailable as exc:
                if time.monotonic() >= give_up_at:
                    self._fail(Unavailable(
                        f"no replica of {what} answered for {self._give_up:g} s: {exc.message}", op_id=self.op_id))
                    return None
                pause = min(self._retry_max, self._retry_first * 2**attempt) * random.uniform(0.5, 1.0)
                attempt += 1
                self._stop.wait(min(pause, max(0.0, give_up_at - time.monotonic())))
                continue
            except Exception as exc:  # noqa: BLE001 - an unexpected failure ends the session, never skips
                log.exception("op=%s reading %s", self.op_id, what)
                self._fail(Unavailable(f"reading {what} failed: {exc!r}", op_id=self.op_id))
                return None
            if trace.reason is not None:
                with self._cond:
                    self._switches += 1
                self._emit("source_switch", index, preferred=trace.preferred, store=trace.store, reason=trace.reason)
            return data, trace
        return None

    # --- feed ----------------------------------------------------------------

    def _feed_loop(self) -> None:
        stdin = self._decoder.stdin
        try:
            got = self._read_with_retries(self.manifest.init, "the initial segment", None)
            if got is None:
                return
            self._write(stdin, got[0])
            total = len(self.manifest.segments)
            while self._next_to_feed < total:
                with self._cond:
                    while self._next_to_feed not in self._fetched and not self._stop.is_set():
                        self._cond.wait(timeout=0.1)
                    if self._stop.is_set():
                        return
                    data = self._fetched.pop(self._next_to_feed)
                    index = self._next_to_feed
                self._write(stdin, data)
                with self._cond:
                    self._delivered.append(self.manifest.segments[index].id)
                    self._next_to_feed += 1
                    self._cond.notify_all()
        except (BrokenPipeError, ValueError, OSError):
            if not self._stop.is_set():
                self._fail(Unavailable("the decoder stopped unexpectedly", op_id=self.op_id))
            return
        finally:
            try:
                stdin.close()
            except OSError:
                pass

    def _write(self, stdin, data: bytes) -> None:
        stdin.write(data)
        self._digest.update(data)

    # --- decode ----------------------------------------------------------------

    def _read_pcm(self) -> None:
        out = self._decoder.stdout
        fd = out.fileno()
        while True:
            try:
                chunk = os.read(fd, 65536)
            except OSError:
                chunk = b""
            if not chunk:
                break
            with self._cond:
                self._pcm += chunk
                if not self._playing and len(self._pcm) >= self._preroll_frames * FRAME_BYTES:
                    self._begin_output_locked()
        self._decoder.wait()
        with self._cond:
            self._decoder_done = True
            if self._stop.is_set():
                return
            if self._decoder.returncode != 0 or self._next_to_feed < len(self.manifest.segments):
                failed = True
            else:
                failed = False
                if not self._playing:
                    # A track shorter than the preroll: play what there is.
                    self._begin_output_locked()
        if failed and self._outcome is None:
            self._fail(Unavailable(f"the decoder exited with code {self._decoder.returncode}", op_id=self.op_id))

    # --- output ----------------------------------------------------------------

    def _begin_output_locked(self) -> None:
        self._playing = True
        self._time_to_start = self._now()
        # Emitting under the lock is fine: _emit only appends and queues.
        self._emit("started", 0, time_to_start=round(self._time_to_start, 3),
                   withdrawal_checked=self.withdrawal_checked)
        threading.Thread(target=self._start_output, name="playback-output-start", daemon=True).start()

    def _start_output(self) -> None:
        """Open the output outside the lock. If it cannot open (no sound card,
        a PortAudio error), nothing would ever pull: the session fails."""
        try:
            self._output.start(self._pull)
        except Exception as exc:  # noqa: BLE001 - any failure here leaves the session silent forever
            log.exception("op=%s starting the audio output", self.op_id)
            self._fail(Unavailable(f"the audio output did not start: {exc}", op_id=self.op_id))

    def _pull(self, frames: int) -> bytes:
        need = frames * FRAME_BYTES
        silence = bytes(need)
        ended = False
        with self._cond:
            if self._outcome is not None or self._paused:
                return silence  # paused: the position stays, nothing is a stall
            available = len(self._pcm)
            if self._stalled_at is not None:
                resume = self._resume_bytes
                if available >= resume or (self._decoder_done and available > 0):
                    self._stall_seconds += time.monotonic() - self._stalled_at
                    duration = time.monotonic() - self._stalled_at
                    self._stalled_at = None
                    self._emit("stall_end", self._current_segment(), duration=round(duration, 3))
                else:
                    return silence
            if available >= need:
                chunk = bytes(self._pcm[:need])
                del self._pcm[:need]
                self._played_frames += frames
                self._cond.notify_all()
                return chunk
            # Not enough audio for this block.
            chunk = bytes(self._pcm) + bytes(need - available)
            self._pcm.clear()
            self._played_frames += available // FRAME_BYTES
            self._cond.notify_all()
            if self._decoder_done and self._next_to_feed == len(self.manifest.segments):
                ended = True
            else:
                self._stalled_at = time.monotonic()
                self._stalls += 1
                self._emit("stall_start", self._current_segment())
        if ended:
            self._finish()
        return chunk

    def _current_segment(self) -> int:
        position_ms = self._played_frames * 1000 / SAMPLE_RATE
        # Called from the sound card's callback: a binary search, not a scan.
        index = bisect.bisect_right(self._starts_ms, position_ms) - 1
        return min(max(index, 0), len(self.manifest.segments) - 1)

    # --- ending ----------------------------------------------------------------

    def _finish(self) -> None:
        expected = [s.id for s in self.manifest.segments]
        if self._delivered != expected:
            self._fail(Unavailable("delivered segments do not match the manifest", op_id=self.op_id))
            return
        self._end("finished")

    def _fail(self, error: DtnError) -> None:
        with self._cond:
            if self._outcome is not None:
                return
            self._error = error
        self._end("failed", error=type(error).__name__, message=error.message)

    def _end(self, outcome: str, **data) -> None:
        with self._cond:
            if self._outcome is not None:
                return
            self._outcome = outcome
            if self._stalled_at is not None:
                self._stall_seconds += time.monotonic() - self._stalled_at
                self._stalled_at = None
            if self._stall_carry is not None:  # ended while paused inside a stall
                self._stall_seconds += self._stall_carry
                self._stall_carry = None
            self._cond.notify_all()
        self._stop.set()
        segment = None if outcome == "finished" else self._current_segment()
        self._emit(outcome, segment, **data)
        threading.Thread(target=self._release, name="playback-release", daemon=True).start()

    def _release(self) -> None:
        """Free the output and the decoder; then mark the session done."""
        try:
            self._output.close()
        except Exception:  # noqa: BLE001
            log.exception("op=%s closing the audio output", self.op_id)
        if self._decoder is not None and self._decoder.poll() is None:
            self._decoder.kill()
            self._decoder.wait()
        summary = self.summary()
        log.info("play end op=%s %s", self.op_id, summary.as_dict())
        self._event_queue.put(None)
        self._done.set()
