"""Offline regressions for the QA journal command-line helpers."""

import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

from qa_reader import parse_frontmatter


class QAToolsTests(unittest.TestCase):
    def setUp(self):
        fixture = tempfile.TemporaryDirectory()
        self.addCleanup(fixture.cleanup)
        self.qa = Path(fixture.name) / ".quality_assurance"
        (self.qa / "remediation").mkdir(parents=True)
        for script in (
            "_frontmatter.py", "add_frontmatter.py", "add_qa_session_frontmatter.py",
            "add_subsystem.py", "qa_reader.py", "sync_qa_docs.py",
        ):
            shutil.copy(Path(__file__).with_name(script), self.qa / script)

    def run_cli(self, script, *args):
        return subprocess.run(
            [sys.executable, str(self.qa / script), *args],
            cwd=self.qa.parent, capture_output=True, text=True, timeout=10,
        )

    def test_reader_uses_exact_delimiters_and_explicit_status(self):
        original = "\ufeff---\r\nremediated: FALSE # pending\r\nnotes: x---y\r\n---\r\n\r\nbody\r\n"
        self.assertEqual(
            parse_frontmatter(original),
            ({"remediated": False, "notes": "x---y"}, "\r\nbody\r\n"),
        )
        for unclosed in ("--- Introduction\nbody", "---\nremediated: false\n"):
            self.assertEqual(parse_frontmatter(unclosed), ({}, unclosed))

    def test_list_counts_invalid_status_as_pending(self):
        (self.qa / "probe.md").write_text(
            "---\nsubsystem: fixture\nremediated: awaiting check\n---\nbody\n",
            encoding="utf-8",
        )
        result = self.run_cli("qa_reader.py", "--list")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertRegex(result.stdout, r"fixture\s+1\s+0\s+1")

    def test_subsystem_migration_is_truthful_and_idempotent(self):
        plain = self.qa / "compiler_note.md"
        plain.write_bytes(b"body gets no frontmatter\r\n")
        report = self.qa / "compiler_review.md"
        report.write_bytes(b"---\r\nnotes: dashes---here\r\n---\r\nbody: subsystem: text\r\n")
        first = self.run_cli("add_subsystem.py")
        self.assertEqual(first.returncode, 0, first.stderr)
        self.assertIn("Done: 1 files tagged", first.stdout)
        self.assertEqual(plain.read_bytes(), b"body gets no frontmatter\r\n")
        self.assertEqual(
            report.read_bytes(),
            b"---\r\nnotes: dashes---here\r\nsubsystem: prompt\r\n---\r\nbody: subsystem: text\r\n",
        )
        self.assertIn("Done: 0 files tagged", self.run_cli("add_subsystem.py").stdout)

    def test_legacy_initialization_preserves_bom_and_crlf(self):
        target = self.qa / "new.md"
        target.write_bytes(b"\xef\xbb\xbf# Review\r\nContents\r\n")
        self.assertEqual(self.run_cli("add_frontmatter.py").returncode, 0)
        self.assertEqual(
            target.read_bytes(),
            b"\xef\xbb\xbf---\r\nremediated: false\r\n---\r\n# Review\r\nContents\r\n",
        )
        self.assertIn("Done: 0 files updated", self.run_cli("add_frontmatter.py").stdout)

    def test_legacy_session_migration_preserves_unrelated_metadata(self):
        target = self.qa / "campaign" / "2026_05_23_decomposer_boundary_analysis.md"
        target.parent.mkdir()
        target.write_bytes(b"---\norigin: journal---key\nremediated: false\n---\n\n# Review\n")
        result = self.run_cli("add_qa_session_frontmatter.py")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(
            target.read_bytes(),
            b"---\norigin: journal---key\nremediated: true\nremediated_date: 2026-05-28\n"
            b"subsystem: campaign\n---\n\n# Review\n",
        )
        self.assertIn("Done: 0 files updated", self.run_cli("add_qa_session_frontmatter.py").stdout)

    def test_sync_records_one_supplied_report_and_preserves_the_body(self):
        untouched = self.qa / "unrelated.md"
        target = self.qa / "probe.md"
        original = b"---\r\nremediated: false\r\nnotes: dashes---here\r\n---\r\n\r\nbody\r\n"
        target.write_bytes(original)
        untouched.write_bytes(original)
        report = self.qa / "remediation" / "report.md"
        report.write_text(
            "# Local test record\n- Selected report: `.quality_assurance/probe.md`\n"
            "- Status: pending\n",
            encoding="utf-8",
        )
        self.assertNotEqual(self.run_cli("sync_qa_docs.py").returncode, 0)
        self.assertNotEqual(self.run_cli("sync_qa_docs.py", str(report)).returncode, 0)
        self.assertEqual(target.read_bytes(), original)
        report.write_text(report.read_text().replace("pending", "completed"), encoding="utf-8")
        updated = self.run_cli("sync_qa_docs.py", str(report))
        self.assertEqual(updated.returncode, 0, updated.stderr)
        saved = target.read_bytes()
        self.assertIn(b"remediated: true\r\n", saved)
        self.assertIn(b'remediation_report: "remediation/report.md"\r\n', saved)
        self.assertIn(b"notes: dashes---here\r\n", saved)
        self.assertTrue(saved.endswith(b"---\r\n\r\nbody\r\n"))
        self.assertEqual(untouched.read_bytes(), original)
        self.assertEqual(list((self.qa / "remediation").iterdir()), [report])
        self.assertEqual(self.run_cli("sync_qa_docs.py", str(report)).returncode, 0)
        self.assertEqual(target.read_bytes(), saved)

    def test_sync_rejects_report_target_outside_qa(self):
        outside = self.qa.parent / "outside.md"
        outside.write_bytes(b"---\nremediated: false\n---\nbody")
        report = self.qa / "remediation" / "report.md"
        report.write_text(
            "- Selected report: `.quality_assurance/../outside.md`\n- Status: completed\n",
            encoding="utf-8",
        )
        self.assertNotEqual(self.run_cli("sync_qa_docs.py", str(report)).returncode, 0)
        self.assertIn(b"remediated: false", outside.read_bytes())


if __name__ == "__main__":
    unittest.main()
