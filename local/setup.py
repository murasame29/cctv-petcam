"""Create private configuration for the single-camera Compose profile."""
import getpass
import json
import os
from pathlib import Path
import secrets
from urllib.parse import quote, urlsplit

os.umask(0o077)
root = Path(__file__).resolve().parents[1]
if not (root / ".env").exists():
    (root / ".env").write_text("PETCAM_DB_PASSWORD=" + secrets.token_hex(24) + "\n")

url = urlsplit(os.environ.get("PETCAM_RTSP_URL") or input("Camera RTSP URL: "))
if url.scheme != "rtsp" or not url.hostname or url.username is not None:
    raise ValueError("Expected RTSP URL without credentials")
user = os.environ.get("PETCAM_USERNAME") or input("Username: ")
password = os.environ.get("PETCAM_PASSWORD") or getpass.getpass()
auth = quote(user, safe="") + ":" + quote(password, safe="")
source = url._replace(netloc=auth + "@" + url.netloc).geturl()
config = {
    "rtspTransports": ["tcp"],
    "rtmp": False, "hls": False, "srt": False,
    "webrtcLocalUDPAddress": "",
    "webrtcLocalTCPAddress": ":18189",
    "webrtcIPsFromInterfaces": False,
    "webrtcAdditionalHosts": ["127.0.0.1"],
    "paths": {"cage": {"source": source, "rtspTransport": "tcp"}},
}
(root / "local/mediamtx.yml").write_text(json.dumps(config, indent=2))
