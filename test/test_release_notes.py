import importlib.util
import unittest
from pathlib import Path
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("release_notes", Path(__file__).resolve().parents[1] / "scripts/release_notes.py")
notes = importlib.util.module_from_spec(spec)
spec.loader.exec_module(notes)
BODY = "### 中文\n\n#### 功能变更\n\n- 更新\n\n### English\n\n#### Changes\n\n- Updated"
HEADER = f"## [3.31.0]({notes.COMPARE_ROOT}v3.30.0...v3.31.0) (2026-12-14)"


class ReleaseNotesTest(unittest.TestCase):
    def test_valid_and_invalid_bilingual_body(self):
        notes.validate_body(BODY)
        malformed = [
            BODY.replace("### English", "### 中文"),
            BODY.replace("- Updated", ""),
            BODY.replace("- Updated", "- Updated\n- Second"),
            BODY.replace("#### Changes", "#### Notes"),
            BODY.replace("- Updated", "- Updated\n#### Changes\n- Again"),
            BODY.replace("- Updated", "- Updated\n- Updated"),
            BODY.replace("- Updated", "- Updated\n**Full Changelog**: bad"),
            BODY.replace("#### Changes", "#### Notes\n- Note\n#### Changes"),
        ]
        for text in malformed:
            with self.subTest(text=text), self.assertRaises(ValueError):
                notes.validate_body(text)

    def test_version_date_and_duplicates(self):
        valid = HEADER + "\n" + BODY
        self.assertIn("3.31.0", notes.read_entries(valid, (3, 31, 0)))
        for malformed in [valid.replace("12-14", "02-31"), valid + "\n" + valid, valid.replace("3.31.0]", "3.31.x]"), "## 3.30.0 (2026-01-01)\nold"]:
            with self.subTest(text=malformed), self.assertRaises(ValueError):
                notes.read_entries(malformed, (3, 31, 0))

    @patch.object(notes, "git")
    def test_compare_uses_previous_real_tag(self, git):
        entries = notes.read_entries(HEADER + "\n" + BODY, (3, 31, 0))
        notes.validate_stream("v", entries, (3, 31, 0), ["3.30.0", "3.31.0"])
        git.assert_called_once_with("merge-base", "--is-ancestor", "refs/tags/v3.30.0", "refs/tags/v3.31.0")
        for tags in (["3.29.0", "3.31.0"], ["3.30.0", "3.31.0", "3.31.1"]):
            with self.subTest(tags=tags), self.assertRaises(ValueError):
                notes.validate_stream("v", entries, (3, 31, 0), tags)
        first = notes.read_entries("## 1.0.0 (2026-12-28)\n" + BODY, (1, 0, 0))
        notes.validate_stream("recorder-v", first, (1, 0, 0), ["1.0.0"])

    @patch.object(notes, "git")
    def test_release_dry_run_requires_exact_tag(self, git):
        def fake_git(*args):
            if args == ("tag", "--list"):
                return "recorder-v1.0.0\nv3.30.0\nv3.31.0\nv3.31.1"
            if args[0] == "rev-parse":
                return "same"
            return ""
        git.side_effect = fake_git
        with patch("sys.argv", ["release_notes.py", "release", "recorder-v1.0.0"]), patch("builtins.print") as emit:
            notes.main()
            self.assertNotIn("Full Changelog", emit.call_args.args[0])
        with patch("sys.argv", ["release_notes.py", "release", "v3.32.0"]), self.assertRaises(ValueError):
            notes.main()


if __name__ == "__main__":
    unittest.main()
