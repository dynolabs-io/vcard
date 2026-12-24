"""Live checks of vCard after the rollout, from outside, with one test card that is deleted again at the end.

Run only once the new servers answer: the first check stops the run on the old ones, before anything else is tried.
    python3 -I live_checks.py
"""
import json
import struct
import sys
import time
import urllib.error
import urllib.request
import uuid
import zlib

API = "https://api.dynolabs.io"
CDN = "https://cdn.dynolabs.io"
WEB = "https://dynolabs.io"
failed = []


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


opener = urllib.request.build_opener(NoRedirect)


def call(method, url, body=None, device=None, token=None, ctype="application/json"):
    headers = {"User-Agent": "vcard-live-check/1"}
    if device:
        headers["X-Device-Id"] = device
    if token:
        headers["Authorization"] = f"Bearer {token}"
    if body is not None:
        headers["Content-Type"] = ctype
        if not isinstance(body, bytes):
            body = json.dumps(body).encode()
    request = urllib.request.Request(url, data=body, method=method, headers=headers)
    try:
        with opener.open(request, timeout=30) as answer:
            return answer.status, answer.read(), answer.headers
    except urllib.error.HTTPError as error:
        return error.code, error.read(), error.headers


def check(what, ok, seen):
    print(f"{'ok  ' if ok else 'FAIL'}  {what}  [{seen}]", flush=True)
    if not ok:
        failed.append(what)
    return ok


def png():
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))
    rows = b"".join(b"\0" + bytes((40, 90, 160)) * 64 for _ in range(64))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 64, 64, 8, 2, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(rows)) + chunk(b"IEND", b""))


owner, stranger = f"live-check-{uuid.uuid4()}", f"live-check-{uuid.uuid4()}"

# Only the new server knows this limit; the question changes nothing on either.
code, body, _ = call("GET", f"{API}/v1/cards/00000000-0000-0000-0000-000000000000", device="x" * 201)
if not check("new server: a device id of 201 characters is refused", code == 400, code):
    sys.exit("The new vcard-api does not answer here. Nothing was changed.")

code, body, _ = call("POST", f"{API}/v1/cards", {"name": "Live Check", "deviceId": owner, "title": "Test card, deleted at once"})
if not check("a card can be made without an account", code == 201, code):
    sys.exit(1)
card = json.loads(body)
slug, address = card["slug"], f"{API}/v1/cards/{card['id']}"
try:
    for who, device in (("another device", stranger), ("no device", None)):
        code, *_ = call("PATCH", address, {"name": "Taken over"}, device=device)
        check(f"{who} cannot change the card", code in (401, 403), code)
        code, *_ = call("DELETE", address, device=device)
        check(f"{who} cannot delete the card", code in (401, 403), code)
        code, *_ = call("POST", f"{CDN}/p/{slug}", png(), device=device, ctype="image/png")
        check(f"{who} cannot put a photo on it", code in (401, 403), code)
        code, *_ = call("DELETE", f"{CDN}/p/{slug}", device=device)
        check(f"{who} cannot remove its photo", code in (401, 403), code)
    code, body, _ = call("GET", f"{API}/v1/c/{slug}")
    check("the public card is unchanged", code == 200 and json.loads(body)["name"] == "Live Check", code)
    check("the public card does not tell the device", owner.encode() not in body, "no device id" if owner.encode() not in body else "LEAK")
    code, *_ = call("PATCH", address, {"company": "Dynolabs"}, device=owner)
    check("the owner can change it", code == 200, code)

    code, body, _ = call("POST", f"{CDN}/p/{slug}", png(), device=owner, ctype="image/png")
    check("the owner can put a photo on it", code == 201, code)
    code, body, _ = call("GET", f"{CDN}/p/{slug}")
    check("the photo comes back unchanged", code == 200 and body == png(), f"{code}, {len(body)} bytes")

    code, body, _ = call("GET", f"{WEB}/c/{slug}")
    check("the profile page shows the card", code == 200 and b"Live Check" in body, code)
    code, body, _ = call("GET", f"{WEB}/c/{slug}/save.vcf")
    check("the contact file downloads", code == 200 and body.startswith(b"BEGIN:VCARD"), code)
    code, body, _ = call("GET", f"{API}/pass/apple?slug={slug}")
    check("the Wallet pass is made", code == 200 and body[:2] == b"PK", f"{code}, {len(body)} bytes")

    code, *_ = call("POST", f"{API}/v1/internal/scan-events", {"targetSlug": slug, "kind": "profile"})
    check("the internal counter is closed from outside", code == 404, code)
    code, body, _ = call("POST", f"{API}/v1/auth/linkedin", {"sub": f"live-check-{uuid.uuid4()}", "email": "live-check@example.com", "name": "Live Check"})
    check("LinkedIn sign-in without our signature is refused", 400 <= code < 500, code)
    start = f"{API}/oauth/linkedin/authorize?state={uuid.uuid4().hex}&redirect="
    code, body, _ = call("GET", start + "dynolabs-vcard%3A%2F%2Foauth%2Flinkedin")
    check("LinkedIn sign-in starts at LinkedIn", code == 200 and b"https://www.linkedin.com/oauth/" in body, code)
    code, *_ = call("GET", start + "https%3A%2F%2Fexample.com%2F")
    check("LinkedIn sign-in never leads to a foreign address", code == 400, code)
    code, *_ = call("GET", f"{API}/v1/users/me", token="not-a-session")
    check("an invalid session is refused", code == 401, code)
    for path in ("/", "/favicon.svg", "/robots.txt", "/sitemap.xml", "/logo.png"):
        code, *_ = call("GET", WEB + path)
        check(f"web page {path}", code == 200, code)
finally:
    code, *_ = call("DELETE", address, device=owner)
    check("the owner can delete the card", code == 204, code)

code, *_ = call("GET", f"{WEB}/c/{slug}")
check("the page of the deleted card is gone", code == 404, code)
for _ in range(10):
    # A new query each time: the photo may stay for a day in caches on the way.
    code, *_ = call("GET", f"{CDN}/p/{slug}?t={uuid.uuid4()}")
    if code == 404:
        break
    time.sleep(3)
check("its photo is gone from the store", code == 404, code)
print(f"{len(failed)} failed" if failed else "all checks passed")
sys.exit(bool(failed))
