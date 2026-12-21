"""Initialize the dedicated host directory without replacing existing material."""
import os
from pathlib import Path
import secrets

root = Path(__file__).resolve().parents[1]
os.umask(0o077)
private = root / "private"
private.mkdir(mode=0o700, exist_ok=True)
if private.is_symlink() or private.stat().st_mode & 0o077:
    raise SystemExit("private/ must be a real directory accessible only to its owner")
for name in ("admin", "app_db", "work_db", "queue_db", "broker_db", "dump_db",
             "broker_key", "model_key", "ts_auth"):
    path = private / name
    if path.exists():
        continue
    with path.open("x") as stream:
        if name not in ("model_key", "ts_auth"):
            stream.write(secrets.token_hex(32) + "\n")
    # Compose bind mounts retain file modes. The 0700 parent protects host access.
    path.chmod(0o444)
for name in (".env", "secrets.env", "agent.env"):
    path = root / name
    if not path.exists():
        with path.open("x") as stream:
            stream.write((root / (name + ".example")).read_text())
print("Prepared local files. Fill .env from a verified release before deployment.")
