"""Match an Apple Silicon archive to a native E2E run by its unpacked contents."""
import hashlib
from pathlib import Path
import subprocess
import sys
import tarfile
import platform
import tempfile

archive = Path(sys.argv[1])
version = Path("VERSION").read_text().strip()
record = Path("scripts/darwin-arm64.sha256")
with tarfile.open(archive) as package:
    entries = []
    for entry in package:
        if entry.isdir():
            continue
        if not entry.isfile():
            sys.exit("unexpected archive member")
        digest = hashlib.sha256(package.extractfile(entry).read()).hexdigest()
        entries.append((entry.name, entry.mode & 0o111, digest))
test = Path("scripts/e2e.py")
fingerprint = hashlib.sha256(test.read_bytes() + repr(sorted(entries)).encode()).hexdigest()
line = f"{version} {fingerprint}\n"
if sys.argv[2:] == ["--record"]:
    if (platform.system(), platform.machine()) != ("Darwin", "arm64"):
        sys.exit("record on native Apple Silicon only")
    with tempfile.TemporaryDirectory() as tmp:
        with tarfile.open(archive) as package:
            package.extractall(tmp, filter="data")
        subprocess.run([sys.executable, test, Path(tmp) / "opsagent", version], check=True)
    record.write_text(line)
elif record.is_file() and record.read_text() == line:
    print("matched")
else:
    print("native")
