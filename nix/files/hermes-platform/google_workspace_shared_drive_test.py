import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import sys
import tempfile
import types
import unittest
from unittest.mock import MagicMock, patch


class SharedDriveTests(unittest.TestCase):
    def setUp(self):
        home = types.ModuleType("_hermes_home")
        home.get_hermes_home = lambda: Path("/unused-profile")
        with patch.dict(sys.modules, {"_hermes_home": home}):
            spec = importlib.util.spec_from_file_location("google_under_test", os.environ["HERMES_GOOGLE_SOURCE"])
            self.api = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(self.api)
        self.service = MagicMock()

    def search(self, pages, *, gws=False, **overrides):
        calls = []
        def result(*args, **kwargs):
            calls.append(dict(kwargs["params"] if gws else kwargs))
            response = pages[len(calls) - 1]
            return response if gws else types.SimpleNamespace(execute=lambda: response)
        args = types.SimpleNamespace(query="root in parents", raw_query=True, max=3, drive_id="shared-1")
        vars(args).update(overrides)
        output, errors = io.StringIO(), io.StringIO()
        with patch.object(self.api, "_gws_binary", return_value="gws" if gws else None), \
                patch.object(self.api, "build_service", return_value=self.service), \
                patch.object(self.api, "_run_gws", side_effect=result), \
                patch.object(self.service.files.return_value, "list", side_effect=result), \
                contextlib.redirect_stdout(output), contextlib.redirect_stderr(errors):
            self.api.drive_search(args)
        return json.loads(output.getvalue()), calls, errors.getvalue()

    def test_python_and_gws_paginate_with_exact_drive_and_bound(self):
        for gws in (False, True):
            with self.subTest(gws=gws):
                data, calls, _ = self.search([
                    {"files": [{"id": "a"}], "nextPageToken": "second"},
                    {"files": [{"id": "b"}, {"id": "c"}], "nextPageToken": "unused"},
                ], gws=gws)
                self.assertEqual([x["id"] for x in data], ["a", "b", "c"])
                self.assertEqual(len(calls), 2)
                self.assertEqual(calls[1]["pageSize"], 2)
                self.assertEqual(calls[1]["pageToken"], "second")
                self.assertTrue(calls[0]["supportsAllDrives"])
                self.assertTrue(calls[0]["includeItemsFromAllDrives"])
                self.assertEqual((calls[0]["corpora"], calls[0]["driveId"]), ("drive", "shared-1"))

    def test_ordinary_shared_folder_does_not_force_drive_corpus(self):
        _, calls, _ = self.search([{"files": []}], drive_id="")
        self.assertNotIn("driveId", calls[0])
        self.assertNotIn("corpora", calls[0])
        self.assertEqual(calls[0]["q"], "root in parents")

    def test_literal_query_escapes_apostrophe_and_backslash(self):
        _, calls, _ = self.search([{"files": []}], query="Boss's \\ notes", raw_query=False)
        self.assertEqual(calls[0]["q"], "fullText contains 'Boss\\'s \\\\ notes'")

    def test_incomplete_search_is_reported(self):
        _, _, error = self.search([{"files": [], "incompleteSearch": True}])
        self.assertIn("incomplete", error)

    def test_empty_pages_cannot_loop_forever(self):
        pages = [{"files": [], "nextPageToken": str(i)} for i in range(10)]
        _, calls, error = self.search(pages)
        self.assertEqual(len(calls), 10)
        self.assertIn("ten-page", error)

    def test_get_supports_shared_drives_in_both_backends(self):
        for gws in (False, True):
            with self.subTest(gws=gws), \
                    patch.object(self.api, "_gws_binary", return_value="gws" if gws else None), \
                    patch.object(self.api, "build_service", return_value=self.service), \
                    patch.object(self.api, "_run_gws", return_value={"id": "file"}) as run, \
                    contextlib.redirect_stdout(io.StringIO()):
                self.service.files.return_value.get.return_value.execute.return_value = {"id": "file"}
                self.api.drive_get(types.SimpleNamespace(file_id="file"))
                params = run.call_args.kwargs["params"] if gws else self.service.files.return_value.get.call_args.kwargs
                self.assertTrue(params["supportsAllDrives"])
                self.assertIn("driveId", params["fields"])

    def test_invalid_limit_is_rejected_before_a_request(self):
        with self.assertRaisesRegex(ValueError, "positive"):
            self.search([], max=0)

    def test_repeated_page_token_is_rejected(self):
        with self.assertRaisesRegex(RuntimeError, "repeated"):
            self.search([{"files": [], "nextPageToken": "same"}] * 2)

    def test_default_download_stays_local_and_never_replaces_existing_content(self):
        http = types.ModuleType("googleapiclient.http")
        http.MediaIoBaseDownload = MagicMock()
        http.MediaIoBaseDownload.return_value.next_chunk.return_value = (None, True)
        args = types.SimpleNamespace(file_id="file", output="", export_mime="")
        with tempfile.TemporaryDirectory() as directory, \
                patch.dict(sys.modules, {"googleapiclient.http": http}), \
                patch.object(self.api, "build_service", return_value=self.service), \
                patch.object(Path, "cwd", return_value=Path(directory)), \
                contextlib.redirect_stdout(io.StringIO()):
            target = Path(directory) / "existing.pdf"
            target.write_bytes(b"keep")
            link = Path(directory) / "link.pdf"
            link.symlink_to(target)
            metadata = self.service.files.return_value.get.return_value.execute
            for name in ("../outside", str(target), "dir/file.pdf", "", ".", "..", "dir\\file.pdf"):
                metadata.return_value = {"name": name, "mimeType": "application/pdf"}
                with self.subTest(name=name), self.assertRaises(ValueError):
                    self.api.drive_download(args)
            for name in (target.name, link.name):
                metadata.return_value = {"name": name, "mimeType": "application/pdf"}
                with self.subTest(name=name), self.assertRaises(FileExistsError):
                    self.api.drive_download(args)
            self.assertEqual(target.read_bytes(), b"keep")
            http.MediaIoBaseDownload.assert_not_called()
            metadata.return_value = {"name": "new.pdf", "mimeType": "application/pdf"}
            self.api.drive_download(args)
            self.assertTrue((Path(directory) / "new.pdf").is_file())
            self.assertTrue(http.MediaIoBaseDownload.call_args.args[0].closed)

    def test_binary_download_uses_shared_drive_metadata_and_media(self):
        http = types.ModuleType("googleapiclient.http")
        http.MediaIoBaseDownload = MagicMock()
        http.MediaIoBaseDownload.return_value.next_chunk.return_value = (None, True)
        self.service.files.return_value.get.return_value.execute.return_value = {
            "id": "file", "name": "report.pdf", "mimeType": "application/pdf"}
        with tempfile.TemporaryDirectory() as directory, \
                patch.dict(sys.modules, {"googleapiclient.http": http}), \
                patch.object(self.api, "build_service", return_value=self.service), \
                contextlib.redirect_stdout(io.StringIO()):
            self.api.drive_download(types.SimpleNamespace(file_id="file", output=str(Path(directory) / "report.pdf"), export_mime=""))
        self.assertTrue(self.service.files.return_value.get.call_args.kwargs["supportsAllDrives"])
        self.assertTrue(self.service.files.return_value.get_media.call_args.kwargs["supportsAllDrives"])


if __name__ == "__main__":
    unittest.main()
