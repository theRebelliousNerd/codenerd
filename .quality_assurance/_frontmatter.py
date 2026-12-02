"""Line-delimited frontmatter for the flat scalar fields in QA journals."""


import os
import tempfile
from pathlib import Path


def atomic_write_text(path: Path, content: str) -> None:
    # Close the temporary file before replacement so Windows can rename it.
    fd, tmp_name = tempfile.mkstemp(dir=path.parent, prefix=".tmp_qa_")
    try:
        with os.fdopen(fd, "w", encoding="utf-8", newline="") as tmp:
            tmp.write(content)
        os.chmod(tmp_name, path.stat().st_mode)
        os.replace(tmp_name, path)
    finally:
        Path(tmp_name).unlink(missing_ok=True)


def split_frontmatter(content):
    """Return frontmatter lines and body, or None and the original document."""
    lines = content.splitlines(keepends=True)
    if not lines or lines[0].lstrip("\ufeff").rstrip() != "---":
        return None, content
    for index, line in enumerate(lines[1:], start=1):
        if line.rstrip() == "---":
            return lines[1:index], "".join(lines[index + 1:])
    return None, content


def scalar_fields(lines):
    """Read the top-level scalar fields used by QA tools."""
    fields = {}
    for line in lines or ():
        key, separator, value = line.partition(":")
        if separator and key and key == key.lstrip() and not key.startswith("#"):
            value = value.strip()
            if value and value[0] not in "\"'":
                value = value.split(" #", 1)[0].rstrip()
            fields[key.rstrip()] = value
    return fields


def boolean(value):
    """Return True or False only for an explicit boolean token."""
    if value is None:
        return None
    if len(value) >= 2 and value[0] == value[-1] and value[0] in "\"'":
        value = value[1:-1].strip()
    return {"true": True, "false": False}.get(value.casefold())
