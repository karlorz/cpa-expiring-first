#!/usr/bin/env python3
"""CI-only synthetic C-ABI fixture for WorkBuddy Global Expiring First.

Every host callback is faked in-process with Python stdlib ctypes. All credentials,
tokens, and billing responses are synthetic; no network, Docker, external service,
or real account is used, and Live/state files stay inside TemporaryDirectory.

Run on Linux amd64 CI (automated in .github/workflows/build.yml Test job on
ubuntu-24.04 immediately after `go test -race ./...`, which gates the 3 builds):

    CGO_ENABLED=1 go build -buildmode=c-shared \
      -o "$RUNNER_TEMP/expiring-first-workbuddy.so" .
    python3 tests/workbuddy_abi_smoke.py "$RUNNER_TEMP/expiring-first-workbuddy.so"

Pass the built shared library path as argv[1]. The script exits non-zero on any
contract violation, unexpected host method/provider URL, host.auth.save, or
assertion failure, and always shuts the plugin down with bounded polling above.
"""
import base64
import ctypes as C
from datetime import datetime, timedelta, timezone
import json
import os
import pathlib
import sys
import tempfile
import threading
import time
import traceback

ROOT = pathlib.Path(__file__).resolve().parent.parent
CST = timezone(timedelta(hours=8))
CYCLE_FORMAT = "%Y-%m-%d %H:%M:%S"
MODEL = "deepseek-v4.1-flash"
REFRESH_PATH = "/plugins/expiring-first/refresh"
DATA_PATH = "/plugins/expiring-first/data"

METER_URL = "https://www.workbuddy.ai/billing/meter/get-user-resource"
METER_URL_V2 = "https://www.workbuddy.ai/v2/billing/meter/get-user-resource"
ALLOWED_METER_URLS = frozenset({METER_URL, METER_URL_V2})

TARGET_PACKAGE_NAMES = frozenset(
    {"free plan subscription", "check-in bonus credits", "bonus pack"}
)

EARLY_ID = "workbuddyglobal-early.json"
EARLY_INDEX = "idx-wb-early"
LATER_ID = "workbuddyglobal-later.json"
LATER_INDEX = "idx-wb-later"
OTHER_ID = "freetier-otherfree.json"
OTHER_INDEX = "idx-other-free"
DISABLED_ID = "workbuddyglobal-disabled.json"
DISABLED_INDEX = "idx-wb-disabled"
CN_ID = "workbuddycn-cn.json"
CN_INDEX = "idx-wb-cn"

# Different host priorities: the later-expiring account has the higher priority.
EARLY_PRIORITY = 10
LATER_PRIORITY = 100
OTHER_PRIORITY = 200

# Only the two enabled WorkBuddy Global accounts may ever receive meter probes.
PROBE_INDICES = frozenset({EARLY_INDEX, LATER_INDEX})

# Clearly synthetic values; never real credentials or usable secrets.
TOKEN_EARLY = "synthetic-workbuddy-early-token-not-a-real-secret"
TOKEN_LATER = "synthetic-workbuddy-later-token-not-a-real-secret"
TOKEN_OTHER = "synthetic-otherfree-token-not-a-real-secret"
TOKEN_DISABLED = "synthetic-workbuddy-disabled-token-not-a-real-secret"
TOKEN_CN = "synthetic-workbuddy-cn-token-not-a-real-secret"


class Buffer(C.Structure):
    _fields_ = [("ptr", C.c_void_p), ("len", C.c_size_t)]


HostCall = C.CFUNCTYPE(
    C.c_int, C.c_void_p, C.c_char_p, C.c_void_p, C.c_size_t, C.POINTER(Buffer)
)
Free = C.CFUNCTYPE(None, C.c_void_p, C.c_size_t)
PluginCall = C.CFUNCTYPE(C.c_int, C.c_char_p, C.c_void_p, C.c_size_t, C.POINTER(Buffer))
Shutdown = C.CFUNCTYPE(None)


class Host(C.Structure):
    _fields_ = [
        ("abi_version", C.c_uint32),
        ("host_ctx", C.c_void_p),
        ("call", HostCall),
        ("free_buffer", Free),
    ]


class Plugin(C.Structure):
    _fields_ = [
        ("abi_version", C.c_uint32),
        ("call", PluginCall),
        ("free_buffer", Free),
        ("shutdown", Shutdown),
    ]


def b64(value):
    return base64.b64encode(value).decode()


def encoded(obj):
    return json.dumps(obj, separators=(",", ":")).encode()


def field(obj, *names, default=None):
    """Read a dict key with exact then case-insensitive fallback for Go JSON casing."""
    if not isinstance(obj, dict):
        return default
    for name in names:
        if name in obj:
            return obj[name]
    lowered = {str(key).lower(): value for key, value in obj.items()}
    for name in names:
        key = name.lower()
        if key in lowered:
            return lowered[key]
    return default


def package_entry(name, size, remain, cycle_end):
    used = size - remain
    return {
        "PackageName": name,
        "CycleEndTime": cycle_end,
        "CapacitySize": size,
        "CapacityRemain": remain,
        "CapacityUsed": used,
        "CycleCapacitySize": size,
        "CycleCapacityRemain": remain,
        "CycleCapacityUsed": used,
    }


def positive_target_rows(accounts, now):
    """Mirror qualifying ranking rows: named target, positive finite Remain, future expiry."""
    out = []
    for row in accounts:
        name = str(row.get("PackageName", "")).strip().lower()
        if name not in TARGET_PACKAGE_NAMES:
            continue
        cycle_size = row.get("CycleCapacitySize") or 0
        if cycle_size > 0:
            remain = row.get("CycleCapacityRemain") or 0
        else:
            remain = row.get("CapacityRemain") or 0
        if not isinstance(remain, (int, float)) or isinstance(remain, bool) or remain <= 0:
            continue
        raw_end = row.get("CycleEndTime") or ""
        if not raw_end:
            continue
        try:
            expires_at = datetime.strptime(raw_end, CYCLE_FORMAT).replace(tzinfo=CST)
        except ValueError:
            continue
        if expires_at > now:
            out.append(row)
    return out


def credential_doc(vendor, realm, domain, token, uid):
    # Personal user-owned account shape: no enterprise id, so no enterprise probe
    # fallback is expected. Both flat and nested auth fields carry the same vendor,
    # realm, domain, and synthetic access token.
    return {
        "type": vendor if vendor.startswith("workbuddy") else "freetier",
        "vendor": vendor,
        "realm": realm,
        "domain": domain,
        "access_token": token,
        "accessToken": token,
        "uid": uid,
        "auth": {
            "accessToken": token,
            "domain": domain,
            "realm": realm,
            "vendor": vendor,
        },
        "account": {"uid": uid},
    }


def candidate(auth_id, priority):
    return {
        "ID": auth_id,
        "Provider": "freetier",
        "Priority": priority,
        "Attributes": {
            "disabled": "false",
            "unavailable": "false",
            "websockets": "false",
        },
    }


def header_values(headers, name):
    if not isinstance(headers, dict):
        return []
    for key, value in headers.items():
        if str(key).lower() == name.lower():
            if isinstance(value, str):
                return [value]
            return list(value or [])
    return []


class FakeHost:
    """In-memory fake CLIProxyAPI host; every I/O callback terminates here."""

    def __init__(self):
        self.lock = threading.RLock()
        self.buffers = {}
        self.errors = []
        self.http_calls = []
        self.save_calls = []
        self.method_counts = {}
        self.zero_target_mode = False
        self.base_time = datetime.now(CST)

        specs = [
            (
                EARLY_ID,
                EARLY_INDEX,
                EARLY_PRIORITY,
                False,
                "workbuddyglobal",
                "workbuddyglobal",
                "global",
                "www.workbuddy.ai",
                TOKEN_EARLY,
                "synthetic-wb-early-uid",
            ),
            (
                LATER_ID,
                LATER_INDEX,
                LATER_PRIORITY,
                False,
                "workbuddyglobal",
                "workbuddyglobal",
                "global",
                "www.workbuddy.ai",
                TOKEN_LATER,
                "synthetic-wb-later-uid",
            ),
            (
                OTHER_ID,
                OTHER_INDEX,
                OTHER_PRIORITY,
                False,
                "freetier",
                "otherfree",
                "global",
                "api.otherfree.invalid",
                TOKEN_OTHER,
                "synthetic-otherfree-uid",
            ),
            (
                DISABLED_ID,
                DISABLED_INDEX,
                50,
                True,
                "workbuddyglobal",
                "workbuddyglobal",
                "global",
                "www.workbuddy.ai",
                TOKEN_DISABLED,
                "synthetic-wb-disabled-uid",
            ),
            (
                CN_ID,
                CN_INDEX,
                60,
                False,
                "workbuddycn",
                "workbuddycn",
                "cn",
                "www.workbuddy.cn",
                TOKEN_CN,
                "synthetic-wb-cn-uid",
            ),
        ]
        self.files = []
        self.by_index = {}
        for (
            auth_id,
            auth_index,
            priority,
            disabled,
            file_type,
            vendor,
            realm,
            domain,
            token,
            uid,
        ) in specs:
            entry = {
                "id": auth_id,
                "name": auth_id,
                "auth_index": auth_index,
                "provider": "freetier",
                "type": file_type,
                "priority": priority,
                "disabled": disabled,
                "unavailable": False,
            }
            doc = credential_doc(vendor, realm, domain, token, uid)
            self.files.append(entry)
            self.by_index[auth_index] = {"entry": entry, "doc": doc, "token": token}

        # Keep CFUNCTYPE wrappers referenced for the entire lifetime of the host.
        self.host_call_cb = HostCall(self._on_host_call)
        self.free_cb = Free(self._on_free_buffer)
        self.host_struct = Host(1, None, self.host_call_cb, self.free_cb)

    def cycle_end(self, hours):
        return (self.base_time + timedelta(hours=hours)).strftime(CYCLE_FORMAT)

    def meter_accounts(self, auth_index):
        if self.zero_target_mode:
            # All three named packages (Bonus Pack included) have zero remaining
            # credits, so no row qualifies even with a future expiry.
            accounts = [
                package_entry("Free Plan Subscription", 500, 0, self.cycle_end(48)),
                package_entry("Check-in Bonus Credits", 400, 0, self.cycle_end(120)),
                package_entry("Bonus Pack", 200, 0, self.cycle_end(6)),
            ]
            assert not positive_target_rows(accounts, self.base_time), (
                f"zero_target fixture unexpectedly has qualifying rows: {accounts}"
            )
            return accounts
        if auth_index == EARLY_INDEX:
            # Early account's ranking row is the positive 6h Bonus Pack (the 1h
            # Bonus Pack has zero credits). Its 48h FPS would lose to later's 24h
            # Check-in, so early only wins when Bonus Pack participates.
            return [
                package_entry("Bonus Pack", 100, 0, self.cycle_end(1)),
                package_entry("Free Plan Subscription", 500, 300, self.cycle_end(48)),
                package_entry("Bonus Pack", 200, 200, self.cycle_end(6)),
            ]
        # Later account: the 2h zero-credit FPS is ignored; earliest positive row is
        # Check-in at 24h (earlier than its own 72h Bonus Pack and earlier than early's
        # 48h FPS, but later than early's 6h Bonus Pack). Later also has higher host priority.
        return [
            package_entry("Check-in Bonus Credits", 400, 250, self.cycle_end(24)),
            package_entry("Bonus Pack", 200, 200, self.cycle_end(72)),
            package_entry("Free Plan Subscription", 300, 0, self.cycle_end(2)),
        ]

    def _respond(self, out, value, ok=True):
        payload = {"ok": ok}
        if ok:
            payload["result"] = value
        else:
            payload["error"] = {
                "code": "fixture",
                "message": "simulated host rejection",
            }
        body = encoded(payload)
        buf = C.create_string_buffer(body)
        ptr = C.addressof(buf)
        self.buffers[ptr] = buf
        out[0] = Buffer(ptr, len(body))
        return 0

    def _handle_http(self, out, req):
        http_method = req.get("Method", req.get("method"))
        url = req.get("URL", req.get("url"))
        auth_index = req.get("auth_index", req.get("AuthIndex"))
        self.http_calls.append(
            {"method": http_method, "url": url, "auth_index": auth_index}
        )
        if http_method != "POST" or url not in ALLOWED_METER_URLS:
            raise AssertionError(f"unexpected provider endpoint: {http_method} {url}")
        if auth_index not in PROBE_INDICES:
            raise AssertionError(
                f"probe for non-target credential auth_index={auth_index!r}"
            )
        headers = req.get("Headers") or req.get("headers") or {}
        auth_header = header_values(headers, "Authorization")
        expected_auth = [f"Bearer {self.by_index[auth_index]['token']}"]
        if auth_header != expected_auth:
            raise AssertionError(
                f"missing synthetic bearer token for auth_index={auth_index}"
            )

        body_obj = {
            "code": 0,
            "data": {
                "Response": {
                    "Data": {
                        "Accounts": self.meter_accounts(auth_index),
                    }
                }
            },
        }
        return self._respond(
            out,
            {
                "StatusCode": 200,
                "Headers": {"Content-Type": ["application/json"]},
                "Body": b64(encoded(body_obj)),
            },
        )

    def _on_host_call(self, ctx, method, ptr, size, out):
        with self.lock:
            try:
                name = method.decode()
                req = json.loads(C.string_at(ptr, size) or b"{}") if size else {}
                self.method_counts[name] = self.method_counts.get(name, 0) + 1
                if name == "host.auth.list":
                    return self._respond(out, {"files": self.files})
                if name == "host.auth.get":
                    auth_index = req.get("auth_index")
                    record = self.by_index.get(auth_index)
                    if record is None:
                        raise AssertionError(
                            f"unknown auth_index in host.auth.get: {auth_index!r}"
                        )
                    return self._respond(
                        out,
                        {
                            "auth_index": auth_index,
                            "name": record["entry"]["name"],
                            "json": record["doc"],
                        },
                    )
                if name == "host.auth.save":
                    self.save_calls.append(str(req.get("name", "")))
                    raise AssertionError("host.auth.save is forbidden in this fixture")
                if name == "host.http.do":
                    return self._handle_http(out, req)
                if name == "host.log":
                    return self._respond(out, {})
                raise AssertionError(f"unexpected host method: {name}")
            except Exception as exc:
                # Never raise through ctypes into Go; record and reject the call.
                self.errors.append(f"{type(exc).__name__}: {exc}")
                return self._respond(out, {}, ok=False)

    def _on_free_buffer(self, ptr, size):
        with self.lock:
            self.buffers.pop(ptr, None)

    def http_call_count(self):
        with self.lock:
            return len(self.http_calls)

    def probe_counts(self):
        with self.lock:
            return {
                idx: sum(1 for item in self.http_calls if item["auth_index"] == idx)
                for idx in sorted(PROBE_INDICES)
            }

    def set_zero_target(self, enabled):
        with self.lock:
            self.zero_target_mode = enabled

    def assert_clean(self):
        with self.lock:
            assert not self.errors, f"host callback errors: {self.errors}"
            assert not self.save_calls, f"host.auth.save called: {self.save_calls}"
            assert self.method_counts.get("host.auth.save", 0) == 0
            for item in self.http_calls:
                assert item["method"] == "POST" and item["url"] in ALLOWED_METER_URLS, (
                    f"non-meter provider call captured: {item}"
                )
                assert item["auth_index"] in PROBE_INDICES, (
                    f"provider call outside 2 global WorkBuddy accounts: {item}"
                )

    def diagnostic_summary(self):
        with self.lock:
            return {
                "errors": list(self.errors),
                "save_calls_count": len(self.save_calls),
                "method_counts": dict(self.method_counts),
                "http_calls_no_headers": [dict(item) for item in self.http_calls],
            }


class AbiClient:
    def __init__(self, plugin):
        self.plugin = plugin

    def call(self, method, req):
        data = encoded(req)
        buf = C.create_string_buffer(data)
        result = Buffer()
        rc = self.plugin.call(
            method.encode(), C.cast(buf, C.c_void_p), len(data), C.byref(result)
        )
        try:
            if result.ptr and result.len:
                raw = C.string_at(result.ptr, result.len)
            else:
                raw = b"{}"
            obj = json.loads(raw)
        finally:
            if result.ptr:
                self.plugin.free_buffer(result.ptr, result.len)
        if rc != 0 or not obj.get("ok"):
            raise AssertionError(f"plugin failure on {method}: rc={rc} envelope={obj}")
        return obj.get("result", {})

    def management(self, method, path, body=b"{}"):
        response = self.call(
            "management.handle",
            {
                "Method": method,
                "Path": path,
                "Query": {},
                "Headers": {},
                "Body": b64(body),
            },
        )
        status = field(response, "StatusCode", "status_code", default=0)
        raw_body = field(response, "Body", "body", default="") or ""
        if isinstance(raw_body, str):
            decoded = base64.b64decode(raw_body) if raw_body else b""
        else:
            decoded = bytes(raw_body)
        payload = json.loads(decoded) if decoded.strip() else {}
        return int(status or 0), payload

    def configure(self, tmpdir, enabled):
        live_state = os.path.join(tmpdir, "live.json")
        pins_state = os.path.join(tmpdir, "fill-first-pins.json")
        assert os.path.isabs(live_state) and os.path.isabs(pins_state)
        yaml_text = (
            f"workbuddy_global_expiry_first: {'true' if enabled else 'false'}\n"
            "probe_interval: 1h\n"
            "write_priorities: false\n"
            "clear_stale_cooldowns: false\n"
            "codex_window_start_ping: false\n"
            f"live_state_file: {json.dumps(live_state)}\n"
            f"fill_first_pins_file: {json.dumps(pins_state)}\n"
        )
        return {"config_yaml": b64(yaml_text.encode())}

    def pick(self, candidates, provider="freetier", providers=None):
        if providers is None:
            providers = ["freetier"]
        req = {
            "Provider": provider,
            "Providers": providers,
            "Model": MODEL,
            "Stream": False,
            "Candidates": candidates,
        }
        assert req["Provider"] == provider and req["Providers"] == list(providers)
        return self.call("scheduler.pick", req)


def pick_parts(response):
    handled = bool(field(response, "Handled", "handled", default=False))
    auth_id = field(response, "AuthID", "auth_id", default="") or ""
    rejected = bool(field(response, "Reject", "reject", default=False))
    return handled, auth_id, rejected


def assert_delegated(label, response):
    handled, auth_id, rejected = pick_parts(response)
    assert not handled and not rejected and not auth_id, (
        f"{label}: expected delegated/unhandled scheduler.pick, got "
        f"handled={handled} reject={rejected} auth_id={auth_id!r} response={response}"
    )


def assert_picked(label, response, expected_id):
    handled, auth_id, rejected = pick_parts(response)
    assert handled and not rejected and auth_id == expected_id, (
        f"{label}: expected handled pick of {expected_id!r}, got "
        f"handled={handled} reject={rejected} auth_id={auth_id!r} response={response}"
    )


def wait_for(predicate, timeout, description):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return
        time.sleep(0.05)
    raise AssertionError(f"timed out after {timeout:.1f}s waiting for {description}")


def wait_quiescent(getter, quiet_period=0.25, timeout=10.0):
    deadline = time.monotonic() + timeout
    last = getter()
    last_change = time.monotonic()
    while time.monotonic() < deadline:
        time.sleep(0.05)
        current = getter()
        if current != last:
            last = current
            last_change = time.monotonic()
        elif time.monotonic() - last_change >= quiet_period:
            return
    raise AssertionError(f"provider calls did not quiesce within {timeout:.1f}s")


def probe_published(client):
    status, view = client.management("GET", DATA_PATH, b"")
    if status != 200 or not isinstance(view, dict):
        return False
    stamp = str(view.get("last_probe_at") or "")
    return bool(stamp) and not stamp.startswith("0001-")


def refresh_cycle(client, fixture, timeout=15.0):
    before_counts = fixture.probe_counts()
    deadline = time.monotonic() + timeout
    last_status, last_payload = 0, None
    while time.monotonic() < deadline:
        status, payload = client.management("POST", REFRESH_PATH, b"{}")
        last_status, last_payload = status, payload
        if status == 200:
            break
        # 502 can mean an initial/async probe cycle is still running; retry bounded.
        time.sleep(0.05)
    else:
        raise AssertionError(
            f"refresh route did not return 200 within {timeout}s: "
            f"status={last_status} body={last_payload}"
        )

    def probed_both_again():
        current = fixture.probe_counts()
        return all(current[idx] > before_counts[idx] for idx in PROBE_INDICES)

    wait_for(
        probed_both_again,
        timeout=timeout,
        description="2 simulated WorkBuddy Global meter probes (2 of 3 primary accounts)",
    )
    wait_quiescent(fixture.http_call_count, quiet_period=0.25, timeout=10.0)
    fixture.assert_clean()


def run_checks(client, fixture, tmpdir):
    def early_c():
        return candidate(EARLY_ID, EARLY_PRIORITY)

    def later_c():
        return candidate(LATER_ID, LATER_PRIORITY)

    def other_c():
        return candidate(OTHER_ID, OTHER_PRIORITY)

    repo_before = set(os.listdir(ROOT))

    # 1. Opt-in disabled at register: no WorkBuddy probes and no handled selection.
    client.call("plugin.register", client.configure(tmpdir, False))
    wait_for(
        lambda: probe_published(client),
        timeout=10.0,
        description="initial disabled probe cycle to publish",
    )
    wait_quiescent(fixture.http_call_count, quiet_period=0.25, timeout=5.0)
    assert fixture.http_call_count() == 0, (
        "WorkBuddy probed while workbuddy_global_expiry_first is false: "
        f"{fixture.http_calls}"
    )
    assert_delegated(
        "flag false initial pick",
        client.pick([later_c(), early_c()]),
    )
    fixture.assert_clean()

    # 2. Enable and refresh; wait bounded for expected 2/3 simulated probes.
    client.call("plugin.reconfigure", client.configure(tmpdir, True))
    refresh_cycle(client, fixture)
    assert fixture.http_call_count() >= 2
    counts = fixture.probe_counts()
    assert counts[EARLY_INDEX] == counts[LATER_INDEX] and counts[EARLY_INDEX] >= 1, (
        f"unbalanced WorkBuddy Global probe counts: {counts}"
    )
    baseline_http = fixture.http_call_count()

    # Early's 6h Bonus Pack beats later's 24h Check-in (and higher host priority).
    assert_picked(
        "early Bonus Pack beats later Check-in and higher host priority (later first in list)",
        client.pick([later_c(), early_c()]),
        EARLY_ID,
    )
    assert_picked(
        "early Bonus Pack beats later Check-in and higher host priority (early first in list)",
        client.pick([early_c(), later_c()]),
        EARLY_ID,
    )

    # Published view and next-pick ranking agree on the 6h Bonus row (200/200),
    # while the Bonus bar keeps the SUM of both display-present Bonus rows (200/300).
    status, normal_view = client.management("GET", DATA_PATH, b"")
    assert status == 200 and isinstance(normal_view, dict), (
        f"data route failed in normal mode: {status} {normal_view}"
    )
    wb_view = field(normal_view, "workbuddy_global", "WorkBuddyGlobal", default={}) or {}
    assert int(field(wb_view, "eligible", "Eligible", default=-1)) == 2, wb_view
    assert field(wb_view, "package_full", "PackageFull") == "Bonus Pack", wb_view
    next_pick = field(wb_view, "next_pick", "NextPick", default={}) or {}
    assert field(next_pick, "auth_id", "AuthID") == EARLY_ID, next_pick
    assert field(next_pick, "package", "Package") == "Bonus Pack", next_pick
    assert float(field(next_pick, "remain", "Remain", default=0)) == 200, next_pick
    assert float(field(next_pick, "total", "Total", default=0)) == 200, next_pick
    bars = field(next_pick, "packages", "Packages", default=[]) or []
    assert len(bars) == 3, bars
    bonus_bar = bars[2]
    assert field(bonus_bar, "name", "Name") == "Bonus Pack", bonus_bar
    assert float(field(bonus_bar, "remain", "Remain", default=-1)) == 200, bonus_bar
    assert float(field(bonus_bar, "total", "Total", default=-1)) == 300, bonus_bar
    assert field(bonus_bar, "present", "Present", default=False) is True, bonus_bar

    # Non-WorkBuddy candidate on host provider freetier is never picked.
    assert_delegated("only non-WorkBuddy candidate", client.pick([other_c()]))
    mixed_vendor = client.pick([other_c(), later_c(), early_c()])
    mv_handled, mv_auth_id, _ = pick_parts(mixed_vendor)
    assert mv_auth_id != OTHER_ID and (
        not mv_handled or mv_auth_id in (EARLY_ID, LATER_ID)
    ), f"non-WorkBuddy candidate picked or unexpected choice: {mixed_vendor}"

    # No eligible candidate delegates.
    assert_delegated("empty candidate pool delegates", client.pick([]))
    assert_delegated(
        "candidate without global target reading delegates",
        client.pick([candidate("workbuddyglobal-unprobed.json", 50)]),
    )

    # Mixed-provider requests delegate.
    assert_delegated(
        "mixed Providers list with freetier Provider delegates",
        client.pick(
            [later_c(), early_c()],
            provider="freetier",
            providers=["freetier", "codex"],
        ),
    )
    assert_delegated(
        "mixed Providers list with empty Provider delegates",
        client.pick(
            [later_c(), early_c()],
            provider="",
            providers=["freetier", "codex"],
        ),
    )
    assert fixture.http_call_count() == baseline_http, (
        "scheduler.pick triggered extra provider HTTP calls"
    )

    # 3. Zero qualifying credits across all three named packages (Bonus Pack included) delegate.
    fixture.set_zero_target(True)
    for idx in sorted(PROBE_INDICES):
        remaining_qualifying = positive_target_rows(
            fixture.meter_accounts(idx), fixture.base_time
        )
        assert not remaining_qualifying, (
            f"zero_target mode still has positive qualifying packages for {idx}: "
            f"{remaining_qualifying}"
        )
    refresh_cycle(client, fixture)
    zero_http = fixture.http_call_count()
    assert_delegated(
        "zero qualifying credits with both candidates delegates",
        client.pick([later_c(), early_c()]),
    )
    assert_delegated(
        "zero qualifying credits single later candidate delegates",
        client.pick([later_c()]),
    )
    assert_delegated(
        "zero qualifying credits single early candidate delegates",
        client.pick([early_c()]),
    )
    status, zero_view = client.management("GET", DATA_PATH, b"")
    assert status == 200 and isinstance(zero_view, dict), (
        f"data route failed in zero_target mode: {status} {zero_view}"
    )
    zero_wb = field(zero_view, "workbuddy_global", "WorkBuddyGlobal", default={}) or {}
    assert int(field(zero_wb, "eligible", "Eligible", default=-1)) == 0, zero_wb
    assert field(zero_wb, "next_pick", "NextPick") is None, zero_wb
    assert fixture.http_call_count() == zero_http

    # Restoring positive target credits restores earliest-target pick.
    fixture.set_zero_target(False)
    refresh_cycle(client, fixture)
    restored_http = fixture.http_call_count()
    assert_picked(
        "restored target credits picks earliest again",
        client.pick([later_c(), early_c()]),
        EARLY_ID,
    )
    assert fixture.http_call_count() == restored_http

    # 4. Toggling off immediately delegates and triggers no new probes or saves.
    before_off_http = fixture.http_call_count()
    client.call("plugin.reconfigure", client.configure(tmpdir, False))
    assert_delegated(
        "toggled off immediately delegates (no refresh)",
        client.pick([later_c(), early_c()]),
    )
    assert_delegated(
        "toggled off stays delegated",
        client.pick([early_c(), later_c()]),
    )
    wait_quiescent(fixture.http_call_count, quiet_period=0.25, timeout=5.0)
    assert fixture.http_call_count() == before_off_http, (
        f"toggling off caused extra provider calls: "
        f"{before_off_http} -> {fixture.http_call_count()}"
    )
    fixture.assert_clean()

    new_repo_entries = set(os.listdir(ROOT)) - repo_before
    assert not new_repo_entries, (
        f"repository root polluted with new entries: {sorted(new_repo_entries)}"
    )

    total_http = fixture.http_call_count()
    print(
        "PASS WorkBuddy Global ABI: opt-in off 0 probes, enabled 2 target probes/cycle "
        f"(2 of 3 primary accounts; {total_http} total simulated meter POSTs, "
        "0 auth saves, non-target/disabled/CN untouched); positive early Bonus Pack "
        "drives earliest-expiry pick over later Check-in and higher host priority, "
        "zero rows ignored, bar SUMs preserved, zero qualifying credits including "
        "Bonus delegate, off/non-WB/mixed delegate; all I/O via ctypes callbacks, no traffic"
    )


def main():
    if len(sys.argv) < 2 or not sys.argv[1]:
        raise SystemExit("usage: workbuddy_abi_smoke.py <path-to-plugin.so>")
    lib_path = sys.argv[1]
    if not os.path.isfile(lib_path):
        raise SystemExit(f"plugin shared library not found: {lib_path}")

    lib = C.CDLL(lib_path)
    init = lib.cliproxy_plugin_init
    init.argtypes = [C.POINTER(Host), C.POINTER(Plugin)]
    init.restype = C.c_int

    fixture = FakeHost()
    plugin = Plugin()
    rc = init(C.byref(fixture.host_struct), C.byref(plugin))
    if rc != 0 or plugin.abi_version != 1:
        raise SystemExit(
            f"cliproxy_plugin_init failed: rc={rc} abi={plugin.abi_version}"
        )

    client = AbiClient(plugin)
    try:
        with tempfile.TemporaryDirectory(prefix="expiring-first-wb-abi-") as tmpdir:
            try:
                run_checks(client, fixture, tmpdir)
            finally:
                plugin.shutdown()
    except Exception:
        traceback.print_exc()
        summary = json.dumps(fixture.diagnostic_summary(), indent=2)
        print(f"fake host diagnostics (tokens omitted):\n{summary}", file=sys.stderr)
        raise


if __name__ == "__main__":
    main()
