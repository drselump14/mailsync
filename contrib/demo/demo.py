#!/usr/bin/env python3
"""Demo fixtures for a terminal mail reader: invented maildirs plus a fake OpenAI-compatible API.

Usage:
  demo.py setup DIR   create maildirs, 14 invented unread messages and config.yaml in DIR
  demo.py serve       run a fake OpenAI-compatible server on 127.0.0.1:18437
"""
import datetime as dt
import email.utils
import hashlib
import json
import math
import os
import struct
import sys
import time
import uuid
import zlib
from email.message import EmailMessage
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PORT = 18437
EMAIL_1 = "work@example.com"
EMAIL_2 = "me@example.com"
INBOX_MD5 = hashlib.md5(b"INBOX").hexdigest()


def dentist_day(now=None):
    now = now or dt.datetime.now()
    days = (1 - now.weekday()) % 7 + 7  # Tuesday of next week
    return (now + dt.timedelta(days=days)).strftime("%A %d %B")


def messages():
    tue = dentist_day()
    return [
        # account, sender name, sender address, subject, body, action, summary, extra headers
        ("work", "Helena Marsh", "helena.marsh@example.org",
         "Service agreement for signature - due Friday",
         ["Hello,", "",
          "Attached is the final version of the service agreement with Northgate Logistics.",
          "Legal has approved all changes from last week's call.",
          "Please sign it and send it back by Friday 17:00 so we can start in January.",
          "If anything is unclear, call me before Thursday.", "",
          "Best regards,", "Helena Marsh", "Contracts Office, Brightwater Legal"],
         "todo", "Sign the Northgate Logistics service agreement and return it by Friday 17:00.", {}),
        ("work", "Tomas Reyes", "tomas.reyes@example.com",
         "Review request: Q1 capacity plan draft",
         ["Hi,", "",
          "Could you review the Q1 capacity plan draft before Thursday noon?",
          "I mostly need a second pair of eyes on the staffing numbers in section 3.",
          "The doc is in the shared planning folder, comments are open.",
          "Fifteen minutes should be enough.", "",
          "Thanks a lot,", "Tomas"],
         "todo", "Tomas asks you to review staffing numbers in the Q1 capacity plan by Thursday noon.", {}),
        ("work", "Priya Nandakumar", "priya.nandakumar@example.com",
         "Team offsite moved to the Harbor Room",
         ["Hi all,", "",
          "Quick but important change: the team offsite is moving.",
          "We will meet in the Harbor Room on the 3rd floor instead of the Atrium.",
          "Start time stays 09:30, lunch is still provided.",
          "Please bring your laptop and the roadmap notes.", "",
          "See you there,", "Priya"],
         "open", "The team offsite moves to the Harbor Room on floor 3, still starting 09:30.", {}),
        ("work", "Pipeline Bot", "ci@example.com",
         "Build #4821 passed on main",
         ["Pipeline #4821 finished successfully.", "",
          "Branch: main", "Commit: 3f9c2e1 Update dependency lockfile",
          "Duration: 6m 42s", "Tests: 1,284 passed, 0 failed", "",
          "This is an automated message."],
         "archive", "CI build 4821 on main passed all tests; no action needed.", {}),
        ("work", "Cloudline Hosting Billing", "billing@example.com",
         "Your invoice INV-20931 from Cloudline Hosting",
         ["Thank you for your payment.", "",
          "Invoice: INV-20931", "Period: November", "Amount: EUR 249.00",
          "Payment method: company card ending 4417", "",
          "You can download the PDF from your billing dashboard.",
          "Cloudline Hosting"],
         "archive", "Cloudline Hosting invoice INV-20931 for EUR 249.00 was paid by card.", {}),
        ("work", "DevSummit Events", "events@example.org",
         "Last chance: 40% off DevSummit passes",
         ["Early bird pricing ends tonight!", "",
          "Join 3,000 developers in Rotterdam for two days of talks and workshops.",
          "Use code EARLY40 for 40% off any pass.", "",
          "Speakers include engineers from Quillstack, Orbital Foods and Tessellate.",
          "Grab your seat before they are gone.", "",
          "DevSummit team"],
         "unsubscribe", "Conference promotion offering 40% off DevSummit passes with code EARLY40.",
         {"List-Unsubscribe": "<mailto:unsubscribe@example.org?subject=unsubscribe>, "
                              "<https://example.org/unsubscribe?u=devsummit>"}),
        ("work", "IT Helpdesk", "it-helpdesk@example.net",
         "URGENT: Your mailbox will be suspended",
         ["Dear user,", "",
          "Your mailbox has exceeded its storage limit and will be suspended in 2 hours.",
          "To avoid losing all your emails, verify your password immediately:",
          "http://example.net/mailbox-verify/login", "",
          "Failure to comply will result in permanent deletion.",
          "IT Helpdesk Team"],
         "spam", "Phishing attempt threatening mailbox suspension to steal your password; do not click.", {}),
        ("personal", "Lindenpark Dental", "reception@example.org",
         "Dentist appointment confirmation for next week",
         ["Dear patient,", "",
          f"This confirms your check-up on {tue} at 10:30.",
          "Lindenpark Dental, Lindenstrasse 12, second floor.",
          "Please arrive ten minutes early and bring your insurance card.",
          "To reschedule, reply to this email at least 24 hours before.", "",
          "Kind regards,", "Reception, Lindenpark Dental"],
         "todo", f"Dentist check-up {tue} at 10:30, Lindenpark Dental, Lindenstrasse 12; arrive early.", {}),
        ("personal", "Marta Kowal", "marta.kowal@example.com",
         "Photos from Grandma's 80th birthday",
         ["Hi dear,", "",
          "I finally sorted the photos from Grandma's birthday party.",
          "She loved the cake you brought, she still talks about it!",
          "The album link is in the family group chat.",
          "Let me know which ones you want printed for her.", "",
          "Hugs,", "Aunt Marta"],
         "open", "Aunt Marta shared photos from Grandma's 80th and asks which ones to print.", {}),
        ("personal", "Jonas Berg", "jonas.berg@example.org",
         "Re: Moving to Lisbon - big news",
         ["Hey!", "",
          "So it is official: I accepted the job and we move to Lisbon in March.",
          "Still a bit unreal, to be honest.",
          "We want to have a goodbye dinner in February, are you in?",
          "Also, you are obviously invited to visit anytime.", "",
          "Talk soon,", "Jonas"],
         "open", "Jonas is moving to Lisbon in March and invites you to a February goodbye dinner.", {}),
        ("personal", "Parcelway Tracking", "tracking@example.com",
         "Your parcel is out for delivery",
         ["Good news! Your parcel is on its way.", "",
          "Tracking number: PW 7731 0092 4415",
          "Expected delivery: today between 13:00 and 17:00",
          "If you are not home, it will go to the nearest pickup point.", "",
          "Parcelway"],
         "archive", "Parcel PW 7731 0092 4415 arrives today between 13:00 and 17:00.", {}),
        ("personal", "Napoli Corner", "deals@example.org",
         "Weekend sale: two pizzas for the price of one",
         ["Hungry this weekend?", "",
          "Order any two large pizzas and pay for only one.",
          "Valid Saturday and Sunday, delivery and pickup.",
          "Use code DOUBLE at checkout.", "",
          "Buon appetito!", "Napoli Corner"],
         "unsubscribe", "Pizza promotion: two large pizzas for the price of one this weekend.",
         {"List-Unsubscribe": "<https://example.org/napoli/unsubscribe?id=88213>"}),
        ("personal", "Fjordline Outfitters", "newsletter@example.com",
         "New arrivals in winter outerwear",
         ["Winter is here, and so is our new collection.", "",
          "Insulated parkas, wool layers and waterproof boots.",
          "Free shipping on orders over EUR 80 this week.", "",
          "Browse the new arrivals in our online store.",
          "Fjordline Outfitters"],
         "unsubscribe", "Clothing newsletter advertising new winter outerwear with free shipping over EUR 80.",
         {"List-Unsubscribe": "<mailto:leave@example.com?subject=unsubscribe>"}),
        ("personal", "Account Security", "security@example.net",
         "Your bank account has been locked - verify now",
         ["Dear customer,", "",
          "We detected unusual activity and your bank account has been locked.",
          "To restore access, confirm your card number and PIN within 24 hours:",
          "http://example.net/secure-banking/unlock", "",
          "Ignoring this message will close your account.",
          "Security Department"],
         "spam", "Phishing email asking for your card number and PIN; delete it and do not respond.", {}),
    ]


def picture(sky, sun, hills, w=960, h=400):
    """A PNG landscape: a sky gradient, a sun and three ridges."""
    top, low = sky
    rows = bytearray()
    ridges = [[h * (0.50 + 0.14 * i) + h * 0.10 * math.sin(x / (95 - 18 * i) + 2 * i) + h * 0.045 * math.sin(x / 31 + i)
               for x in range(w)] for i in range(3)]
    for y in range(h):
        t = y / h
        back = bytes(int(a + (b - a) * t) for a, b in zip(top, low))
        rows.append(0)
        for x in range(w):
            c = bytes(sun) if (x - w * 0.72) ** 2 + (y - h * 0.30) ** 2 < (h * 0.13) ** 2 else back
            for i in range(3):
                if y > ridges[i][x]:
                    c = bytes(hills[i])
            rows += c

    def part(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))
    return (b"\x89PNG\r\n\x1a\n" + part(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0))
            + part(b"IDAT", zlib.compress(bytes(rows), 9)) + part(b"IEND", b""))


WINTER = (((70, 120, 180), (205, 225, 240)), (255, 250, 225), ((150, 175, 200), (85, 115, 145), (35, 60, 85)))
SUNSET = (((90, 60, 130), (255, 170, 110)), (255, 225, 140), ((165, 90, 120), (110, 55, 95), (55, 30, 65)))


def card(title, text, price, colour):
    return (f'<td width="33%" valign="top" style="padding:8px"><div style="background:{colour};height:70px;'
            f'border-radius:8px"></div><p style="margin:10px 0 2px"><b>{title}</b></p>'
            f'<p style="margin:0;color:#667">{text}</p><p style="margin:6px 0;color:#b4532a"><b>{price}</b></p></td>')


# subject: (picture, HTML); the picture is attached and shown by its cid
HTML = {
    "New arrivals in winter outerwear": (WINTER, f"""<body style="margin:0;background:#eef2f5;font-family:Helvetica,Arial,sans-serif">
<div style="max-width:640px;margin:0 auto;background:#ffffff">
<div style="background:#23405a;color:#ffffff;padding:16px 24px;font-size:20px"><b>FJORDLINE</b> OUTFITTERS</div>
<img src="cid:picture" width="640" style="display:block;width:100%">
<div style="padding:20px 24px">
<h1 style="margin:0 0 8px;color:#23405a;font-size:26px">Winter is here</h1>
<p style="color:#445;margin:0 0 14px">Insulated parkas, wool layers and waterproof boots. Free shipping on orders over EUR 80 this week.</p>
<table width="100%" cellspacing="0" cellpadding="0"><tr>
{card("Ridge parka", "Down, waterproof", "EUR 189", "#4f7696")}{card("Wool layer", "Merino, midweight", "EUR 64", "#b4532a")}{card("Trail boots", "Lined, high grip", "EUR 129", "#5c6b4a")}
</tr></table>
<p style="text-align:center;margin:18px 0 6px"><a href="https://example.com/winter" style="background:#b4532a;color:#ffffff;padding:12px 28px;border-radius:6px;text-decoration:none"><b>See the collection</b></a></p>
</div></div></body>"""),
    "Photos from Grandma's 80th birthday": (SUNSET, """<body style="margin:0;background:#ffffff;font-family:Georgia,serif;font-size:17px;color:#333">
<div style="max-width:640px;margin:0 auto;padding:20px 24px">
<p>Hi dear,</p>
<p>I finally sorted the photos from Grandma's birthday party. <b>She loved the cake you brought</b>, she still talks about it!</p>
<img src="cid:picture" width="592" style="display:block;width:100%;border-radius:10px">
<p style="color:#888;font-size:14px;text-align:center"><i>The view from the terrace, just before dinner</i></p>
<p>The album link is in the family group chat. Let me know which ones you want printed for her.</p>
<p>Hugs,<br>Aunt Marta</p></div></body>"""),
}


def overview():
    return (f"You have 14 unread messages: sign the Northgate service agreement by Friday 17:00, "
            f"review Tomas's Q1 capacity plan by Thursday noon, and attend the dentist on {dentist_day()} at 10:30. "
            "The rest are an offsite room change, family news from Marta and Jonas, three routine "
            "notifications, three promotions, and two phishing emails to delete.")


def setup(target):
    root = os.path.abspath(target)
    if os.path.exists(root) and (not os.path.isdir(root) or os.listdir(root)):
        sys.exit(f"refusing: {root} exists and is not empty")
    os.makedirs(root, exist_ok=True)
    for acct in ("work", "personal"):
        for sub in ("cur", "new", "tmp"):
            os.makedirs(os.path.join(root, "mail", acct, "INBOX", sub), mode=0o700, exist_ok=True)
        for p in ("", "INBOX", "INBOX/cur", "INBOX/new", "INBOX/tmp"):
            os.chmod(os.path.join(root, "mail", acct, p), 0o700)
    now = time.time()
    msgs = messages()
    order = [3, 10, 0, 7, 12, 4, 8, 1, 11, 5, 13, 2, 9, 6]  # interleave senders over time
    counters = {"work": 0, "personal": 0}
    for slot, idx in enumerate(order):
        acct, name, addr, subject, body, _, _, extra = msgs[idx]
        ts = int(now - 20 * 3600 + 600 + slot * (20 * 3600 - 1200) / 13)
        m = EmailMessage()
        m["From"] = email.utils.formataddr((name, addr))
        m["To"] = EMAIL_1 if acct == "work" else EMAIL_2
        m["Subject"] = subject
        m["Date"] = email.utils.formatdate(ts, localtime=True)
        m["Message-ID"] = f"<{uuid.uuid4().hex[:16]}.{ts}@example.com>"
        for k, v in extra.items():
            m[k] = v
        m.set_content("\n".join(body) + "\n")
        if subject in HTML:
            pic, html = HTML[subject]
            m.add_alternative(html, subtype="html")
            m.get_payload()[1].add_related(picture(*pic), "image", "png", cid="<picture>", filename="picture.png")
        counters[acct] += 1
        n = counters[acct]
        h = hashlib.md5(f"{subject}{ts}".encode()).hexdigest()[:12]
        fname = f"{ts}_{n}.demo.{h},U={n},FMD5={INBOX_MD5}:2,"
        path = os.path.join(root, "mail", acct, "INBOX", "new", fname)
        with open(path, "wb") as f:
            f.write(m.as_bytes())
        os.utime(path, (ts, ts))
    config = f"""general:
  maildir_root: {root}/mail
  state_dir: {root}/state
  notify: false
index:
  path: {root}/state/index.db
views:
  enabled: false
  triage: false
summary:
  provider: openai
  endpoint: http://127.0.0.1:{PORT}/v1
  model: demo
account:
  - {{name: work, host: 127.0.0.1, user: {EMAIL_1}, send_cmd: "false"}}
  - {{name: personal, host: 127.0.0.1, user: {EMAIL_2}, send_cmd: "false"}}
"""
    with open(os.path.join(root, "config.yaml"), "w") as f:
        f.write(config)
    print(f"created {len(msgs)} messages and {root}/config.yaml")


def text_of(content):
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        return "\n".join(p.get("text", "") for p in content if isinstance(p, dict))
    return ""


def reply_for(req):
    msgs = req.get("messages") or []
    system = "\n".join(text_of(m.get("content")) for m in msgs if m.get("role") == "system")
    users = [text_of(m.get("content")) for m in msgs if m.get("role") == "user"]
    last = users[-1] if users else ""
    if "exactly two lines" in system:
        for m in messages():
            if m[3] in last:
                return f"Action: {m[5]}\nSummary: {m[6]}"
        return "Action: archive\nSummary: Routine message with nothing that needs your attention."
    return overview()


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def send_json(self, obj, code=200):
        data = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path.rstrip("/") == "/v1/models":
            self.send_json({"object": "list", "data": [
                {"id": "demo", "object": "model", "created": 1700000000, "owned_by": "demo"}]})
        else:
            self.send_json({"error": {"message": "not found"}}, 404)

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length) if length else b""
        if self.path.rstrip("/") != "/v1/chat/completions":
            return self.send_json({"error": {"message": "not found"}}, 404)
        try:
            req = json.loads(raw or b"{}")
        except ValueError:
            return self.send_json({"error": {"message": "invalid JSON"}}, 400)
        content = reply_for(req)
        cid, created = "chatcmpl-" + uuid.uuid4().hex[:24], int(time.time())
        model = req.get("model") or "demo"
        if not req.get("stream"):
            return self.send_json({
                "id": cid, "object": "chat.completion", "created": created, "model": model,
                "choices": [{"index": 0, "message": {"role": "assistant", "content": content},
                             "finish_reason": "stop"}],
                "usage": {"prompt_tokens": len(raw) // 4, "completion_tokens": len(content) // 4,
                          "total_tokens": (len(raw) + len(content)) // 4}})
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Connection", "close")
        self.end_headers()
        self.close_connection = True

        def chunk(delta, finish=None):
            obj = {"id": cid, "object": "chat.completion.chunk", "created": created, "model": model,
                   "choices": [{"index": 0, "delta": delta, "finish_reason": finish}]}
            self.wfile.write(f"data: {json.dumps(obj)}\n\n".encode())
            self.wfile.flush()

        chunk({"role": "assistant", "content": ""})
        words = content.split(" ")
        for i, w in enumerate(words):
            chunk({"content": w if i == len(words) - 1 else w + " "})
            time.sleep(0.02)
        chunk({}, "stop")
        self.wfile.write(b"data: [DONE]\n\n")
        self.wfile.flush()


def serve():
    srv = ThreadingHTTPServer(("127.0.0.1", PORT), Handler)
    srv.daemon_threads = True
    print(f"fake OpenAI API on http://127.0.0.1:{PORT}/v1 (Ctrl-C to stop)", file=sys.stderr)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "setup":
        setup(sys.argv[2])
    elif len(sys.argv) == 2 and sys.argv[1] == "serve":
        serve()
    else:
        sys.exit(__doc__)
