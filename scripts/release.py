"""Build portable CLI archives from tracked examples and verify their contents."""
import hashlib
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
os.chdir(ROOT)
version = Path("VERSION").read_text().strip()
if not re.fullmatch(r"v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)", version):
    sys.exit("invalid VERSION")
if os.getenv("GITHUB_REF_TYPE") == "tag" and os.environ["GITHUB_REF_NAME"] != version:
    sys.exit("tag does not match VERSION")

out = ROOT / "dist" / version
out.mkdir(parents=True, exist_ok=True)
files = subprocess.check_output(
    ["git", "ls-files", "-z", "README.md", "runbooks", "eval/cases", "eval/fixtures"],
).decode().split("\0")[:-1]
host = subprocess.check_output(["go", "env", "GOOS", "GOARCH"], text=True).split()
checks = []
with tempfile.TemporaryDirectory() as tmp:
    stage = Path(tmp) / "opsagent"
    for name in files:
        dest = stage / name
        dest.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(name, dest)
    for system in ("linux", "darwin", "windows"):
        for arch in ("amd64", "arm64"):
            exe = stage / ("opsagent.exe" if system == "windows" else "opsagent")
            target = f"opsagent_{version}_{system}_{arch}"
            print("Building", target, flush=True)
            subprocess.run([
                "go", "build", "-trimpath", "-buildvcs=false", "-mod=readonly",
                "-ldflags", f"-s -w -X main.version={version}",
                "-o", exe, "./cmd/opsagent",
            ], check=True, env=dict(os.environ, CGO_ENABLED="0", GOOS=system, GOARCH=arch))
            fmt = "zip" if system == "windows" else "gztar"
            archive = Path(shutil.make_archive(str(out / target), fmt, tmp, "opsagent"))
            exe.unlink()
            if host == [system, arch]:
                unpack = Path(tmp) / "unpack"
                shutil.unpack_archive(archive, unpack)
                subprocess.run([sys.executable, "scripts/e2e.py", unpack / "opsagent", version],
                               check=True)
            checks.append(f"{hashlib.sha256(archive.read_bytes()).hexdigest()}  {archive.name}\n")
(out / "SHA256SUMS").write_text("".join(checks))
print(out)
