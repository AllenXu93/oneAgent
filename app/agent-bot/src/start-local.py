"""Start the bot in the foreground with the user's existing oneAgent Gateway."""
import os
from pathlib import Path
from urllib.parse import urlsplit

try:
    import tomllib
except ImportError:
    raise SystemExit("start:local 需要 Python 3.11 或更新版本")

path = Path.home() / ".config/oneagent/config.toml"
try:
    with path.open("rb") as config:
        remote = tomllib.load(config)["remote"]
    url = remote["url"].rstrip("/")
    dest = urlsplit(url)
    token = remote["token"]
    ca = remote.get("ca")
except (OSError, ValueError, KeyError, TypeError, AttributeError):
    raise SystemExit(f"无法读取 {path} 的 [remote] 配置") from None

if not remote.get("enabled") or not token or not dest.hostname or dest.username or dest.password or dest.query or dest.fragment:
    raise SystemExit("请检查 oneAgent [remote] 的 enabled、url 和 token")
if dest.scheme != "https" and not (dest.scheme == "http" and dest.hostname in {"localhost", "127.0.0.1", "::1"}):
    raise SystemExit("远程 Gateway 必须使用 HTTPS")

# Never separate the credential from its configured origin. Pass both to Node
# before .env is parsed, with the CA available during TLS initialization.
env = dict(os.environ, ONEAGENT_URL=url, ONEAGENT_TOKEN=token)
if ca:
    pem = Path(ca).expanduser()
    if not pem.is_file():
        raise SystemExit("找不到 [remote] 的 CA 证书")
    env["NODE_EXTRA_CA_CERTS"] = str(pem.resolve())
os.execvpe("node", ["node", "--env-file=.env", "src/main.js"], env)
