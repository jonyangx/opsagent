"""Exercise the CLI as a user, isolated from any previous replay or audit output."""
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


def require(ok, message):
    if not ok:
        raise SystemExit(message)


def run(*args, code=0):
    cmd = [str(binary), *args]
    result = subprocess.run(cmd, cwd=work, capture_output=True, text=True,
                            encoding="utf-8", timeout=60)
    require(result.returncode == code,
            f"{cmd} exited {result.returncode}: {result.stdout} {result.stderr}")
    return result.stdout if not code else result.stderr


with tempfile.TemporaryDirectory() as tmp:
    work = Path(tmp)
    if len(sys.argv) == 3:
        root = Path(sys.argv[1]).resolve()
        binary = root / ("opsagent.exe" if sys.platform == "win32" else "opsagent")
        require(run("version").strip() == "opsagent " + sys.argv[2], "wrong version")
    else:
        root = Path(__file__).resolve().parents[1]
        binary = work / ("opsagent.exe" if sys.platform == "win32" else "opsagent")
        subprocess.run(["go", "build", "-o", binary, "./cmd/opsagent"], cwd=root, check=True)
    for name in ("runbooks", "eval/cases", "eval/fixtures"):
        shutil.copytree(root / name, work / name)

    book = "runbooks/checkout-latency.yaml"
    run("runbook-validate", "--runbook", book)
    result = json.loads(run("diagnose", "eval/fixtures/checkout-deploy", "--runbook", book))
    require(result["incident"] == "INC-1001" and "v1.8.2" in result["conclusion"], result)
    trace = work / result["trace_file"]
    rows = [json.loads(line) for line in trace.read_text().splitlines()]
    observed = {r["obs"]["id"] for r in rows if r["kind"] == "observe"}
    refs = {r["obs_id"] for r in result["refs"]}
    require(len(refs) >= 2 and refs <= observed, "unresolved evidence")
    audit = trace.with_suffix(".events.jsonl")
    run("audit", "verify", str(audit))
    events = audit.read_text()
    require("concluded" in events, "missing conclusion")
    audit.write_text(events.replace("concluded", "modified", 1))
    require("audit verify:" in run("audit", "verify", str(audit), code=1), "tamper accepted")

    run("replay", "--root", ".", "eval/cases")
    reports = json.loads((work / "eval/out/report.json").read_text())
    names = {r["case"] for r in reports}
    require({"checkout-deploy-latency", "llm-stub-conclude", "selftest-no-evidence"} <= names,
            "missing cases")
    for report in reports:
        require(report["pass"] and (work / report["trace_file"]).stat().st_size, report)
        run("audit", "verify", report["audit_file"])
    print("E2E PASS: validate, diagnose, evidence, audit, tamper rejection, replay")
