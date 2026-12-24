"""Scan tracked text, new commit snapshots and identities without echoing matches."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import unicodedata

ALIAS = r"[A-Za-z0-9-]+(?:\[bot\])?"
NOREPLY = re.compile(r"(?:noreply@github\.com|(?:\d+\+)?" + ALIAS + r"@users\.noreply\.github\.com)", re.I)
EMAIL = re.compile(r"[\w.+%\[\]-]+@[\w-]+(?:\.[\w-]+)*\.[a-z]{2,}(?![a-z0-9_-])", re.I | re.ASCII)
RULES = {
    "mobile": r"(?<![A-Za-z0-9])(?:\+?86[ -]?)?1[3-9]\d[ -]?\d{4}[ -]?\d{4}(?![A-Za-z0-9])",
    "identity-number": r"(?<!\w)[1-9]\d{5}(?:19|20)\d{2}[01]\d[0-3]\d{4}[xX\d](?!\w)",
    "home-path": r"(?:/(?:Users|home)/|[a-zA-Z]:[\\/]Users[\\/])[^/\\\s]+",
    "personal-name": r"(?:(?:姓名|联系人|真实姓名)\s*[:=]\s*[\u3400-\u9fff]{2,4})",
}


def git(*args):
    return subprocess.check_output(["git", *args], stderr=subprocess.DEVNULL)


def reject(where, kind):
    raise SystemExit(f"privacy: {where} [{kind}] 请移除私人信息或使用 GitHub noreply 身份")


def scan(data, where, private=()):
    text = unicodedata.normalize("NFKC", data.decode("utf-8", "replace"))
    if re.search(
            r"[a-zA-Z][a-zA-Z0-9_.-]{2,}\([\u3400-\u9fff]{2,4}\)", data.decode("utf-8", "replace")):
        reject(where, "personal-name")
    if any(term in text.casefold() for term in private):
        reject(where, "private-term")
    for email in EMAIL.finditer(text):
        if not NOREPLY.fullmatch(email.group()):
            reject(where, "email")
    for kind, pattern in RULES.items():
        if re.search(pattern, text, re.ASCII):
            reject(where, kind)


def identity(name, email, where):
    if not re.fullmatch(ALIAS, name.decode("utf-8", "replace")) or not NOREPLY.fullmatch(email.decode("utf-8", "replace")):
        reject(where, "commit-identity")


def check():
    # Optional local terms stay outside the repository and are never sent to CI.
    private = []
    if os.environ.get("OPSAGENT_PRIVATE_TERMS"):
        private = [s.strip().casefold() for s in Path(os.environ["OPSAGENT_PRIVATE_TERMS"]).read_text().splitlines() if s.strip()]

    def inspect(data, where):
        scan(data, where, private)

    def files(paths, revision=None):
        for index, path in enumerate(paths.split(b"\0")):
            if not path:
                continue
            where = f"{revision[:10] if revision else 'worktree'} file#{index+1}"
            inspect(path, where)
            name = os.fsdecode(path)
            if revision is None:
                f = Path(name)
                if f.is_symlink():
                    data = os.fsencode(os.readlink(f))
                elif f.is_file():
                    data = f.read_bytes()
                else:
                    continue
            else:
                data = git("cat-file", "blob", revision + ":" + name)
            inspect(data, where)

    def commits(base, head):
        for sha in git("rev-list", head, "--not", base).decode().splitlines():
            raw = git("show", "-s", "--format=%an%x00%ae%x00%cn%x00%ce%x00%B", sha)
            an, ae, cn, ce, _ = raw.split(b"\0", 4)
            identity(an, ae, sha[:10] + " author")
            identity(cn, ce, sha[:10] + " committer")
            inspect(raw, sha[:10])
            paths = git("diff-tree", "--root", "-m", "-r", "--no-commit-id", "--name-only",
                        "--diff-filter=ACMRT", "-z", sha)
            files(paths, sha)

    if sys.argv[1:] == ["--pre-push"]:
        for line in sys.stdin:
            _, head, ref, old = line.split()
            if set(head) == {"0"}:
                continue
            inspect(ref.encode(), "ref")
            commits("origin/main" if set(old) == {"0"} else old, head)
    elif len(sys.argv) == 3 and sys.argv[1] == "--commit-msg":
        for who in ("GIT_AUTHOR_IDENT", "GIT_COMMITTER_IDENT"):
            raw = git("var", who)
            name, tail = raw.rsplit(b" <", 1)
            identity(name, tail.split(b">")[0], who)
            inspect(raw, who)
        inspect(Path(sys.argv[2]).read_bytes(), "commit message")
        files(git("diff", "--cached", "--name-only", "--diff-filter=ACMRT", "-z"), "")
    else:
        files(git("ls-files", "-z"))
        event = os.environ.get("GITHUB_EVENT_NAME")
        if event == "pull_request":
            pr = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())["pull_request"]
            inspect(json.dumps([pr["title"], pr["body"], pr["head"]["ref"]], ensure_ascii=False).encode(), "PR")
            commits(pr["base"]["sha"], pr["head"]["sha"])
        elif event == "push" and os.environ.get("GITHUB_REF_TYPE") == "branch":
            before = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())["before"]
            commits(before, "HEAD")
        else:
            commits("origin/main", "HEAD")
    print("privacy: GREEN")


if __name__ == "__main__":
    try:
        check()
    except (OSError, subprocess.CalledProcessError, ValueError, KeyError):
        sys.exit("privacy: 检查未完成，请确认完整 Git 历史、文件及事件数据可读")
