#!/usr/bin/env python3
"""Offline ARM64 C-ABI staging. Synthetic callbacks only; never a real account."""
import base64
import ctypes as C
import json
import os
import pathlib
import sys
import threading
import time

ROOT = pathlib.Path("/work/state")
LIB = "/work/expiring-first.so"
IDS = ("p", "a", "b")
PHASE = sys.argv[1] if len(sys.argv) > 1 else "first"
assert PHASE in ("first", "reload", "failed-write")
# This test must run in the disposable no-network namespace.
interfaces = [line.split(":")[0].strip() for line in pathlib.Path("/proc/net/dev").read_text().splitlines()[2:]]
assert interfaces == ["lo"], f"not isolated: {interfaces}"

class Buffer(C.Structure):
    _fields_ = [("ptr", C.c_void_p), ("len", C.c_size_t)]

HostCall = C.CFUNCTYPE(C.c_int, C.c_void_p, C.c_char_p, C.c_void_p, C.c_size_t, C.POINTER(Buffer))
Free = C.CFUNCTYPE(None, C.c_void_p, C.c_size_t)
PluginCall = C.CFUNCTYPE(C.c_int, C.c_char_p, C.c_void_p, C.c_size_t, C.POINTER(Buffer))
Shutdown = C.CFUNCTYPE(None)

class Host(C.Structure):
    _fields_ = [("abi_version", C.c_uint32), ("host_ctx", C.c_void_p), ("call", HostCall), ("free_buffer", Free)]

class Plugin(C.Structure):
    _fields_ = [("abi_version", C.c_uint32), ("call", PluginCall), ("free_buffer", Free), ("shutdown", Shutdown)]

def b64(value):
    return base64.b64encode(value).decode()

def encoded(obj):
    return json.dumps(obj, separators=(",", ":")).encode()

lock = threading.RLock()
buffers = {}
errors = []
used = {"p": 57, "a": 0, "b": 0}
priorities = {"p": 100, "a": 99, "b": 98} if PHASE != "reload" else {"p": 98, "a": 100, "b": 99}
RESET_WEEK=int(time.time())+432000
RESET_SHORT=int(time.time())+14400
probes = 0
writes = 0
fail_writes = PHASE == "failed-write"

def respond(out, value, ok=True):
    body = encoded({"ok": ok, **({"result":value} if ok else {"error":{"code":"fixture","message":"simulated host rejection"}})})
    buf = C.create_string_buffer(body)
    ptr = C.addressof(buf)
    buffers[ptr] = buf
    out[0] = Buffer(ptr,len(body))
    return 0

@HostCall
def host_call(ctx, method, ptr, size, out):
    global probes, writes
    with lock:
        try:
            name = method.decode()
            req = json.loads(C.string_at(ptr,size) or b"{}")
            if name == "host.auth.list":
                return respond(out, {"files":[{"id": i+".json","name": i+".json","auth_index":i,"provider":"codex","type":"codex","priority":priorities[i],"account_type":"oauth","websockets":True} for i in IDS]})
            if name == "host.auth.get":
                i = req["auth_index"]; assert i in IDS
                return respond(out, {"auth_index":i,"name":i+".json","json":{"type":"codex", "access_token":"synthetic-fixture-not-a-real-token","priority":priorities[i]}})
            if name == "host.auth.save":
                i = req["name"].removesuffix(".json"); assert i in IDS
                obj=req["json"]; assert obj["type"]=="codex" and obj["access_token"]=="synthetic-fixture-not-a-real-token"
                assert set(obj)=={"type","access_token","priority"}
                writes += 1
                if fail_writes: return respond(out, {}, ok=False)
                priorities[i]=obj["priority"]
                return respond(out,{"name":i+".json"})
            if name == "host.http.do":
                # Every HTTP request is handled here; no sockets are opened.
                assert req.get("Method")=="GET" and req.get("URL")=="https://chatgpt.com/backend-api/wham/usage"
                i=req["auth_index"];assert i in IDS
                probes += 1
                window={"used_percent":used[i],"limit_window_seconds":604800,"reset_at":RESET_WEEK}
                short={"used_percent":0,"limit_window_seconds":18000,"reset_at":RESET_SHORT}
                body={"plan_type":"team" if i=="p" else "plus","rate_limit":{"primary_window":short,"secondary_window":window}}
                return respond(out, {"StatusCode":200,"Body":b64(encoded(body))})
            if name == "host.log":
                return respond(out, {})
            raise AssertionError("unexpected host method: "+name)
        except Exception as e:
            errors.append(type(e).__name__+": "+str(e))
            return respond(out, {}, ok=False)

@Free
def free_buffer(ptr, size):
    with lock:
        buffers.pop(ptr, None)

host = Host(1,None,host_call,free_buffer)
lib = C.CDLL(LIB)
init = lib.cliproxy_plugin_init
init.argtypes = [C.POINTER(Host),C.POINTER(Plugin)]
init.restype = C.c_int
plugin = Plugin()
assert init(C.byref(host), C.byref(plugin))==0 and plugin.abi_version==1

def call(method, req):
    data=encoded(req)
    buf=C.create_string_buffer(data)
    result=Buffer()
    rc=plugin.call(method.encode(),C.cast(buf,C.c_void_p),len(data),C.byref(result))
    try: obj=json.loads(C.string_at(result.ptr,result.len))
    finally: plugin.free_buffer(result.ptr,result.len)
    assert rc==0 and obj.get("ok"), f"plugin failure: {method}"
    return obj.get("result",{})

def configure(allowlist=None):
    cfg="live_state_file: /work/state/live.json\nprobe_interval: 1h\nwrite_priorities: true\nprefer_unused_codex: true\ncodex_window_start_ping: false\nclear_stale_cooldowns: false\nfill_first_pins: [{kind: auth, id: p.json}]\n"
    if allowlist: cfg+="live_auth_ids: ["+", ".join(i+".json" for i in allowlist)+"]\n"
    return {"config_yaml":b64(cfg.encode())}

def pick(model,ws=False,disable=None):
    candidates=[{"ID":i+".json","Provider":"codex","Priority":priorities[i],"Attributes":{"websockets":"true" if ws else "false","disabled":"true" if i==disable else "false"}} for i in IDS]
    result=call("scheduler.pick",{"Provider":"codex","Providers":["codex"],"Model":model,"Candidates":candidates})
    return result.get("Handled",result.get("handled")),result.get("AuthID",result.get("auth_id",""))

def management(method,path):
    response=call("management.handle",{"Method":method,"Path":path})
    assert response.get("StatusCode",response.get("status_code"))==200
    return json.loads(base64.b64decode(response.get("Body", response.get("body"))))

def await_probe():
    deadline=time.monotonic()+10
    while time.monotonic()<deadline:
        if probes>=3 and (PHASE=="reload" or writes>=3) and (ROOT/"expiring-first-live-fallback-order.json").exists():return
        time.sleep(.05)
    raise AssertionError("initial synthetic probe did not complete")

def compare_text_host(expected):
    actual=sorted(IDS,key=lambda i:-priorities[i])
    if actual!=expected:
        return False
    assert sorted(priorities.values())==[98,99,100]
    assert pick("gpt-6.1-sol")==(True,expected[0]+".json"),"actual handled non-WS text pick mismatch"
    handled,_=pick("gpt-6.1-sol",ws=True)
    assert not handled,"WS path should delegate to host built-in fill-first"
    return True

def check(expected,live_first="p"):
    assert compare_text_host(expected),f"actual host priorities diverged: {priorities}, expected {expected}"
    assert pick("gpt-live-1-codex",True)==(True,live_first+".json"),"actual Live pick moved"
    view=management("GET","/plugins/expiring-first/data")
    assert view["version"]=="0.3.35" and view["live"]["fallback_order_ready"]
    assert view["live"]["next_auth_id"]==live_first+".json"
    for row in view["combined_accounts"]:
        assert row["fill_first"]==priorities[row["auth_id"].removesuffix(".json")]
    assert len(view["combined_accounts"])==3

def refresh(a,b):
    used.update(a=a,b=b)
    management("POST","/plugins/expiring-first/refresh")

try:
    registration=call("plugin.register",configure())
    await_probe()
    if PHASE=="failed-write":
        assert not compare_text_host(["a","b","p"]), "acceptance incorrectly passed despite host rejecting writes"
        assert pick("gpt-live-1-codex",True)==(True,"p.json")
        print("PASS negative-control host write rejected; acceptance denied")
    elif PHASE=="reload":
        check(["a","b","p"])
        print("PASS persisted independent Live order restored in fresh process")
    else:
        check(["a","b","p"])
        refresh(0.2,0);check(["b","p","a"])
        refresh(0.2,1);check(["p","b","a"])
        # Capture new Text priorities while Live still points to its baseline #1.
        refresh(0,1);check(["a","p","b"])
        refresh(0,0);check(["a","b","p"])
        assert pick("gpt-live-1-codex",True)==(True,"p.json")
        assert pick("gpt-live-1-codex",True,disable="p")== (True,"a.json")
        # Explicit allowlist is intentionally different from the saved automatic order.
        call("plugin.reconfigure",configure(["b","p","a"]))
        assert pick("gpt-live-1-codex",True)==(True,"b.json")
        call("plugin.reconfigure",configure())
        assert pick("gpt-live-1-codex",True)==(True,"p.json")
        assert os.stat(ROOT/"expiring-first-live-fallback-order.json").st_mode & 0o777 == 0o600
        print("PASS synthetic host ABI Text, Live fallback, explicit allowlist, failover, status parity")
    assert not errors,errors
    print(f"ABI {plugin.abi_version}: {probes} simulated GET probes / {writes} synthetic writes; no external traffic")
finally:
    plugin.shutdown()
