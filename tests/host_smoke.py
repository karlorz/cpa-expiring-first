#!/usr/bin/env python3
"""Exact host integration fixture for Linux arm64, isolated network namespace only.

Requires /work/CLIProxyAPI and /work/hoststate/plugins/linux/arm64/expiring-first.so;
an isolated localhost mapping for chatgpt.com, a disposable self-signed TLS CA/key
(/work/hoststate/ca.pem, ca.key), and no external network interfaces. The files,
client key, management key, token strings and SDP in this test are fictional.
Do not run this script against a real or shared CPA process.
"""
import base64, json, os, pathlib, re, signal, ssl, subprocess, threading, time, urllib.request, urllib.error
from http.server import ThreadingHTTPServer, BaseHTTPRequestHandler
assert [line.split(":")[0].strip() for line in pathlib.Path("/proc/net/dev").read_text().splitlines()[2:]]==["lo"]

work=pathlib.Path("/work/hoststate"); auths=work/"auths"; auths.mkdir(exist_ok=True)
lock=threading.Lock(); used={"p":57,"a":0,"b":0}; requests=[]; expire=int(time.time())+432000; short=int(time.time())+14400

def jwt(i):
 def b(obj):return base64.urlsafe_b64encode(json.dumps(obj).encode()).decode().rstrip("=")
 return b({"alg":"none","typ":"JWT"})+"."+b({"sub":"fixture-"+i,"email":f"{i}@example.invalid","exp":expire,"https://api.openai.com/auth":{"chatgpt_account_id":"fixture-"+i,"chatgpt_plan_type":"team" if i=="p" else "plus"}})+"."
for i,prio in {"p":100,"a":99,"b":98}.items():
 data={"type":"codex","email":f"{i}@example.invalid","access_token":"fixture-"+i,"refresh_token":"fixture-refresh-"+i,"id_token":jwt(i),"account_id":"fixture-"+i,"last_refresh":"2099-01-01T00:00:00Z","expired":"2099-01-01T00:00:00Z","plan_type":"team" if i=="p" else "plus","priority":prio,"websockets":True}
 (auths/(i+".json")).write_text(json.dumps(data))

class FakeProvider(BaseHTTPRequestHandler):
 def log_message(self,*args):pass
 def answer(self,code,obj):
  body=json.dumps(obj).encode();self.send_response(code);self.send_header("Content-Type","application/json");self.send_header("Content-Length",str(len(body)));self.end_headers();self.wfile.write(body)
 def who(self):
  token=self.headers.get("Authorization","").removeprefix("Bearer ")
  candidate=token.removeprefix("fixture-")
  if candidate not in used:
   acct=self.headers.get("Chatgpt-Account-Id","").removeprefix("fixture-");candidate=acct if acct in used else "unknown"
  return candidate
 def do_GET(self):
  i=self.who()
  if "/wham/usage" in self.path and i in used:
   with lock:
    requests.append(("probe",i))
    week={"used_percent":used[i],"limit_window_seconds":604800,"reset_at":expire}
   self.answer(200,{"plan_type":"team" if i=="p" else "plus","rate_limit":{"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_at":short},"secondary_window":week}})
  else:
   with lock:requests.append(("unmatched-get",i,self.path))
   self.answer(404,{"error":"unrecognized fixture route"})
 def do_POST(self):
  i=self.who();body=self.rfile.read(int(self.headers.get("Content-Length","0")))
  if i not in used:self.answer(404,{"error":"unknown fixture identity"});return
  if "/responses" in self.path:
   with lock:requests.append(("text",i))
   model=json.loads(body or "{}").get("model","gpt-5.3-codex")
   obj={"id":"resp_fixture","object":"response","created_at":int(time.time()),"status":"completed","model":model,"output":[{"id":"msg_fixture","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"fixture","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}
   # Codex executor uses SSE for both upstream modes.
   payload=("event: response.completed\ndata: "+json.dumps({"type":"response.completed","response":obj})+"\n\n").encode()
   self.send_response(200);self.send_header("Content-Type","text/event-stream");self.send_header("Content-Length",str(len(payload)));self.end_headers();self.wfile.write(payload)
  elif "/realtime/calls" in self.path:
   with lock:requests.append(("live",i))
   payload=b"v=0\r\ns=synthetic-loopback\r\n"
   self.send_response(201);self.send_header("Content-Type","application/sdp");self.send_header("Location","/v1/realtime/calls/fixture-"+str(len(requests)));self.send_header("Content-Length",str(len(payload)));self.end_headers();self.wfile.write(payload)
  else:self.answer(404,{"error":"unrecognized fixture route"})

srv=ThreadingHTTPServer(("127.0.0.1",443),FakeProvider)
ctx=ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER);ctx.load_cert_chain(str(work/"ca.pem"),str(work/"ca.key"));srv.socket=ctx.wrap_socket(srv.socket,server_side=True)
threading.Thread(target=srv.serve_forever,daemon=True).start()
# DNS, CA and fake provider test within the same isolated namespace.
req=urllib.request.Request("https://chatgpt.com/backend-api/wham/usage",headers={"Authorization":"Bearer fixture-p"})
with urllib.request.urlopen(req,context=ssl.create_default_context(cafile=str(work/"ca.pem")),timeout=3) as response:assert json.load(response)["plan_type"]=="team"
requests.clear()
cfg=work/"config.yaml";cfg.write_text('''
config-version: 8
server:
  host: "127.0.0.1"
  port: 18317
management:
  allow-remote: false
  secret-key: "synthetic-management-key"
  disable-control-panel: true
access:
  api-keys: ["synthetic-client-key"]
oauth:
  auth-dir: /work/hoststate/auths
routing:
  strategy: fill-first
plugins:
  enabled: true
  dir: /work/hoststate/plugins
  configs:
    expiring-first:
      enabled: true
      priority: 110
      live_state_file: /work/hoststate/live.json
      probe_interval: 1h
      write_priorities: true
      prefer_unused_codex: true
      codex_window_start_ping: false
      clear_stale_cooldowns: false
      fill_first_pins: [{kind: auth, id: p.json}]
''')
log=work/"host.log"
with log.open("wb") as out:
 p=subprocess.Popen(["/work/CLIProxyAPI","-config",str(cfg),"-local-model"],cwd=work,stdout=out,stderr=subprocess.STDOUT,start_new_session=True)
try:
 def get(path,key=None,body=None,method=None):
  headers={"Authorization":"Bearer "+key} if key else {}
  if body is not None:headers["Content-Type"]="application/json"
  req=urllib.request.Request("http://127.0.0.1:18317"+path,data=json.dumps(body).encode() if body is not None else None,headers=headers,method=method)
  with urllib.request.urlopen(req,timeout=5) as response:return json.load(response)
 def wait(fn, timeout=18):
  end=time.monotonic()+timeout
  while time.monotonic()<end:
   if p.poll() is not None:raise RuntimeError("exact CPA exited")
   try:
    v=fn()
    if v:return v
   except (urllib.error.URLError,ValueError,KeyError):pass
   time.sleep(.15)
  raise RuntimeError("exact host gate timed out")
 endpoint="/v0/resource/plugins/expiring-first/data"
 def state(order):
  v=get(endpoint)
  if v.get("version")!="0.3.35":return None
  ranks={i:json.loads((auths/(i+".json")).read_text())["priority"] for i in used}
  if ranks!={order[0]:100,order[1]:99,order[2]:98}:return None
  if not v["live"]["fallback_order_ready"] or v["live"]["next_auth_id"]!="p.json":return None
  if v["first_priority_label"]=="":return None
  return v
 wait(lambda:get(endpoint).get("version")=="0.3.35")
 get("/v0/management/plugins/expiring-first/refresh","synthetic-management-key",{})
 try:first=wait(lambda:state(["a","b","p"]))
 except RuntimeError:
  v=get(endpoint);print("stage debug",{"version":v.get("version"),"probes":len(requests),"unmatched":[x for x in requests if x[0]=="unmatched-get"],"rows":len(v.get("combined_accounts",[])),"errors":v.get("accounts_failed"),"outcomes":[(x.get("provider"),x.get("error")) for x in v.get("probe_outcomes",[])] if isinstance(v.get("probe_outcomes"),list) else "count","last_probe_at":v.get("last_probe_at")})
  raise
 print("PASS exact CPA host loaded ABI; genuine host auth-file text priorities A/B/P; independent Live first P")
 model_infos=get("/v1/models","synthetic-client-key")
 mids=[x["id"] for x in model_infos.get("data",[]) if isinstance(x,dict) and x.get("id")]
 model=next((m for m in ("gpt-6.1-sol","gpt-5.3-codex","gpt-5-codex","gpt-5.2-codex","gpt-5.1-codex") if m in mids),None)
 assert model, "no fixture Codex model registered in exact host"
 # Actual host built-in selection after delegated text pick; fixture upstream records
 # the synthetic account selected, independent of plugin management view.
 def text(want):
  with lock:start=len(requests)
  try:get("/v1/responses","synthetic-client-key",{"model":model,"input":"synthetic fixture","stream":False})
  except (urllib.error.URLError,ValueError):pass
  with lock:seen=[i for verb,i in requests[start:] if verb=="text"]
  assert seen==[want],f"exact host selected {seen}; expected {want}"
 def live_pick(want):
  with lock:start=len(requests)
  req=urllib.request.Request("http://127.0.0.1:18317/v1/realtime/calls",data=json.dumps({"sdp":"v=0\r\ns=fixture\r\n","session":{"model":"gpt-live-1-codex"}}).encode(),headers={"Authorization":"Bearer synthetic-client-key","Content-Type":"application/json"})
  try:
   with urllib.request.urlopen(req,timeout=5) as response:status=response.status;response.read()
  except urllib.error.HTTPError as e:status=e.code
  with lock:seen=[x[1] for x in requests[start:] if x[0]=="live"]
  assert seen==[want] and 200<=status<300,f"local actual Live request selected {seen}, HTTP {status}, wanted {want}"
 text("a");live_pick("p")
 with lock:used.update(a=0.2,b=0)
 get("/v0/management/plugins/expiring-first/refresh","synthetic-management-key",{})
 wait(lambda:state(["b","p","a"]));text("b");live_pick("p")
 with lock:used.update(a=0.2,b=1)
 get("/v0/management/plugins/expiring-first/refresh","synthetic-management-key",{})
 wait(lambda:state(["p","b","a"]));text("p");live_pick("p")
 get("/v0/management/plugins/expiring-first/config","synthetic-management-key",{"live_auth_ids":["b.json","p.json","a.json"]},"PATCH")
 wait(lambda: get(endpoint)["live"]["next_auth_id"]=="b.json");live_pick("b")
 get("/v0/management/plugins/expiring-first/config","synthetic-management-key",{"live_auth_ids":[]},"PATCH")
 wait(lambda: get(endpoint)["live"]["next_auth_id"]=="p.json");live_pick("p")
 print("PASS actual CPA synthetic Live picks P/P/P, explicit B then automatic P")
 print(f"PASS exact CPA host ran actual Text fill-first A→B→Pin on {model}, with all requests to local TLS fixture")
 with lock:print("synthetic local TLS probes",sum(v=="probe" for v,_ in requests),"actual local text picks",sum(v=="text" for v,_ in requests),"actual local live picks",sum(v=="live" for v,_ in requests),"external traffic impossible in loopback-only namespace")
finally:
 if p.poll() is None:
  os.killpg(p.pid,signal.SIGTERM)
  try:p.wait(timeout=6)
  except subprocess.TimeoutExpired:os.killpg(p.pid,signal.SIGKILL);p.wait(timeout=3)
 srv.shutdown()
