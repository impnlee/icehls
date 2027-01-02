#!/usr/bin/env python3
"""Run one impnlee Streaming Server benchmark: 1-minute FFmpeg MP3 push + many HLS listeners.

Measures the server process CPU (from /proc/<pid>/stat), memory (RSS samples
and peak RSS from /proc/<pid>/status) and bytes delivered.
"""
import base64
import json
import os
import signal
import subprocess
import sys
import time
import urllib.error
import urllib.request

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
BENCH = os.path.join(ROOT, ".bench")
FFMPEG = "/opt/freebuff/ffmpeg/bin/ffmpeg"
GO = os.path.expanduser("~/tools/go/bin/go")
WEB = "127.0.0.1:18080"
SRC = "127.0.0.1:18000"
AUTH = "Basic " + base64.b64encode(b"admin:changeme").decode()


def http_get(url, headers=None, timeout=5):
    req = urllib.request.Request(url, headers=headers or {})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, r.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()
    except Exception:
        return 0, b""


def proc_stat(pid):
    with open(f"/proc/{pid}/stat") as f:
        data = f.read()
    # Fields after the closing parenthesis of comm.
    rest = data.rsplit(")", 1)[1].split()
    utime, stime = int(rest[11]), int(rest[12])
    return utime + stime


def proc_status(pid):
    out = {}
    with open(f"/proc/{pid}/status") as f:
        for line in f:
            if ":" in line:
                k, v = line.split(":", 1)
                out[k.strip()] = v.strip()
    rss = int(out.get("VmRSS", "0 kB").split()[0])
    hwm = int(out.get("VmHWM", "0 kB").split()[0])
    return rss, hwm, int(out.get("Threads", "0"))


def pin(cpu):
    """Return a preexec_fn that pins the child process to one CPU core."""
    def fn():
        os.sched_setaffinity(0, {cpu})
    return fn


def wait_for(fn, timeout, what):
    end = time.time() + timeout
    while time.time() < end:
        if fn():
            return True
        time.sleep(0.1)
    raise RuntimeError(f"timeout waiting for {what}")


def main():
    binary = os.path.abspath(sys.argv[1])
    label = sys.argv[2]
    listeners = int(sys.argv[3]) if len(sys.argv) > 3 else 200
    out_path = sys.argv[4] if len(sys.argv) > 4 else os.path.join(BENCH, f"result-{label}.json")
    poll = sys.argv[5] if len(sys.argv) > 5 else "1s"
    jitter = sys.argv[6] if len(sys.argv) > 6 else "200ms"

    rundir = os.path.join(BENCH, f"run-{label}")
    os.makedirs(rundir, exist_ok=True)
    cfg_path = os.path.join(rundir, "icehls.json")
    cfg = {
        "listen": WEB,
        "source_listen": SRC,
        "source_password": "changeme",
        "admin_password": "changeme",
        "mounts": [{"path": "/stream", "name": "Bench Radio"}],
        "hls": {"segment_duration": 4, "playlist_size": 6},
        "update_check": False,
        "auto_update": False,
    }
    with open(cfg_path, "w") as f:
        json.dump(cfg, f)

    audio = os.path.join(BENCH, "tone.mp3")
    if not os.path.exists(audio):
        subprocess.run([
            FFMPEG, "-hide_banner", "-loglevel", "error", "-y",
            "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=90",
            "-ac", "2", "-c:a", "libmp3lame", "-b:a", "128k", audio,
        ], check=True)

    loadgen = os.path.join(BENCH, "loadgen")
    if not os.path.exists(loadgen):
        env = dict(os.environ, GOPATH=os.path.expanduser("~/gopath"), GOCACHE=os.path.expanduser("~/gocache"))
        subprocess.run([GO, "build", "-o", loadgen, os.path.join(ROOT, "bench", "loadgen.go")], check=True, env=env)

    log_path = os.path.join(rundir, "server.log")
    log = open(log_path, "w")
    srv = subprocess.Popen([binary, "-config", cfg_path], stdout=log, stderr=subprocess.STDOUT, cwd=rundir, preexec_fn=pin(0))
    try:
        wait_for(lambda: http_get(f"http://{WEB}/healthz")[0] == 200, 10, "server health")

        feed_log = open(os.path.join(rundir, "ffmpeg.log"), "w")
        feed = subprocess.Popen([
            FFMPEG, "-hide_banner", "-loglevel", "warning", "-re",
            "-i", audio, "-t", "80", "-c:a", "copy",
            "-content_type", "audio/mpeg", "-f", "mp3",
            f"icecast://source:changeme@{SRC}/stream",
        ], stdout=feed_log, stderr=subprocess.STDOUT, preexec_fn=pin(1))
        try:
            wait_for(lambda: http_get(f"http://{WEB}/hls/stream/index.m3u8")[0] == 200, 20, "first segment")
            # Let the segment window fill and the stream settle.
            time.sleep(4)

            status0 = json.loads(http_get(f"http://{WEB}/status-json.xsl")[1])
            ice0 = status0["icestats"]["source"]
            st0 = http_get(f"http://{WEB}/status.xsl")[1].decode()

            base_cpu = proc_stat(srv.pid)
            base_wall = time.time()
            rss_samples = []
            hwm = 0
            threads_max = 0
            lg_out = os.path.join(BENCH, f"loadgen-{label}.json")
            lg_log = open(os.path.join(rundir, "loadgen.log"), "w")
            lg = subprocess.Popen(
                [loadgen, "-base", f"http://{WEB}", "-mount", "stream",
                 "-listeners", str(listeners), "-duration", "60s", "-out", lg_out,
                 "-poll", poll, "-jitter", jitter],
                stdout=lg_log, stderr=subprocess.STDOUT, preexec_fn=pin(1),
            )
            # Wait for loadgen to report it started; sample the server process.
            time.sleep(1.0)
            while lg.poll() is None:
                rss, h, th = proc_status(srv.pid)
                rss_samples.append(rss)
                hwm = max(hwm, h)
                threads_max = max(threads_max, th)
                time.sleep(0.5)
            lg_end_wall = time.time()
            end_cpu = proc_stat(srv.pid)
            lg_rc = lg.returncode
            lg_log.close()
            rss, h, th = proc_status(srv.pid)
            hwm = max(hwm, h)
            status1 = json.loads(http_get(f"http://{WEB}/status-json.xsl")[1])
            ice1 = status1["icestats"]["source"]
        finally:
            feed.send_signal(signal.SIGTERM)
            try:
                feed.wait(timeout=5)
            except subprocess.TimeoutExpired:
                feed.kill()
                feed.wait()
            feed_log.close()

        with open(lg_out) as f:
            lg_summary = json.load(f)

        cpu_ticks = end_cpu - base_cpu
        tick = os.sysconf("SC_CLK_TCK")
        window = lg_summary["elapsed_sec"]
        cpu_sec = cpu_ticks / tick
        result = {
            "label": label,
            "binary": binary,
            "listeners": listeners,
            "window_sec": round(window, 2),
            "cpu_user_sys_sec": round(cpu_sec, 3),
            "cpu_percent_one_core": round(cpu_sec / window * 100, 1),
            "rss_avg_mb": round(sum(rss_samples) / len(rss_samples) / 1024, 2) if rss_samples else None,
            "rss_peak_mb": round(hwm / 1024, 2),
            "threads_peak": threads_max,
            "poll": poll,
            "jitter": jitter,
            "loadgen_rc": lg_rc,
            "client": lg_summary,
            "server_bytes_sent_segments": ice1["total_bytes_sent"] - ice0["total_bytes_sent"],
            "server_listeners_reported": ice1["listeners"],
            "server_listener_peak": status1["icestats"]["listener_peak"],
            "server_peak_mount": ice1.get("listener_peak"),
            "status_page_before_has_stats": "Data sent to listeners" in st0,
            "pinned": True,
        }
        with open(out_path, "w") as f:
            json.dump(result, f, indent=2)
        print(json.dumps(result, indent=2))
    finally:
        srv.send_signal(signal.SIGTERM)
        try:
            srv.wait(timeout=5)
        except subprocess.TimeoutExpired:
            srv.kill()
            srv.wait()
        log.close()


if __name__ == "__main__":
    main()
