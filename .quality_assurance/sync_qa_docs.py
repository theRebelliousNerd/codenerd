"""Record the remediation status from one explicitly selected completed report."""

import argparse
import json
import re
import sys
from datetime import date
from pathlib import Path

from _frontmatter import atomic_write_text, boolean, scalar_fields, split_frontmatter


QA_DIR = Path(__file__).resolve().parent


def sync(report_path: Path) -> bool:
    """Update the report's named QA document and link the supplied evidence."""
    report_path = report_path.resolve(strict=True)
    report_path.relative_to(QA_DIR / "remediation")
    if report_path.suffix != ".md":
        raise ValueError("remediation report must be Markdown")
    report = report_path.read_text(encoding="utf-8-sig")
    selected = re.findall(r"(?m)^- Selected report: `([^\r\n`]+)`[ \t]*$", report)
    statuses = re.findall(r"(?m)^- Status: ([^\r\n]+)$", report)
    if len(selected) != 1 or len(statuses) != 1 or statuses[0].strip() != "completed":
        raise ValueError("remediation report needs one Selected report and a completed Status")
    recorded_path = Path(selected[0])
    if recorded_path.parts[:1] != (QA_DIR.name,):
        raise ValueError("selected report must identify a document inside the QA directory")
    target = QA_DIR.joinpath(*recorded_path.parts[1:]).resolve(strict=True)
    if "remediation" in target.relative_to(QA_DIR).parts or target.suffix != ".md":
        raise ValueError("selected report must identify a QA Markdown document")

    # Use newline='' so replacing metadata leaves the document body untouched.
    with target.open(encoding="utf-8", newline="") as source:
        content = source.read()
    lines, body = split_frontmatter(content)
    status = boolean(scalar_fields(lines).get("remediated"))
    if status is True:
        return False
    if status is not False:
        raise ValueError("QA document needs an explicit remediated: false field")

    newline = "\r\n" if content.partition("\n")[0].endswith("\r") else "\n"
    fields = {"remediated", "remediated_date", "remediation_report"}
    retained = [line for line in lines if line.partition(":")[0].rstrip() not in fields]
    evidence = json.dumps(report_path.relative_to(QA_DIR).as_posix(), ensure_ascii=False)
    prefix = "\ufeff" if content.startswith("\ufeff") else ""
    frontmatter = [
        f"{prefix}---{newline}",
        *retained,
        f"remediated: true{newline}",
        f"remediated_date: {date.today().isoformat()}{newline}",
        f"remediation_report: {evidence}{newline}",
        f"---{newline}",
    ]
    atomic_write_text(target, "".join(frontmatter) + body)
    print(f"Recorded remediation evidence for {target.relative_to(QA_DIR)}")
    return True


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("report", type=Path, help="completed Markdown report under remediation/")
    args = parser.parse_args()
    try:
        if not sync(args.report):
            print("QA document already records remediation")
    except (OSError, ValueError) as exc:
        print(f"Could not sync QA remediation: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
