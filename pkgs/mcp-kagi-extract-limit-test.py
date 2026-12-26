#!/usr/bin/env python3
"""Tests mcp-kagi-extract-limit.patch on the installed kagimcp package.

The check phase of mcp-kagi.nix runs this file. The test calls the
kagi_search_fetch tool with a stub in place of the client of the Kagi API,
so it does not reach the network.
"""

import asyncio
import json
import os
import types
import unittest
from unittest import mock

os.environ["KAGI_API_KEY"] = "test"

from fastmcp import Client  # noqa: E402
from kagimcp import server  # noqa: E402


def search(*pages, **arguments):
    """Return the results of a search in which Kagi finds the given pages."""
    results = [
        {"url": f"https://example.com/{i}", "title": "Page", "snippet": page}
        for i, page in enumerate(pages)
    ]
    body = json.dumps({"meta": {}, "data": {"search": results}}).encode()
    response = types.SimpleNamespace(status=200, data=body, headers={})
    api = mock.Mock()
    api.search_without_preload_content.return_value = response

    async def call():
        async with Client(server.mcp) as client:
            arguments["query"] = "test"
            return await client.call_tool("kagi_search_fetch", arguments)

    with mock.patch.object(server, "_clients_for", return_value=(api, None)):
        result = asyncio.run(call())
    return json.loads(result.content[0].text)["search"]


def content(page):
    """Return the content of one extracted page."""
    [result] = search(page, extract_count=1)
    return result["content"]


class LimitTest(unittest.TestCase):
    def test_default_limit(self):
        [result] = search("a" * 10001, extract_count=1)
        self.assertEqual(result["content"], "a" * 10000)
        self.assertIn("first 10000 of 10001 characters", result["cut"])
        self.assertIn("extract_max_chars", result["cut"])

    def test_page_at_the_limit(self):
        [result] = search("a" * 10000, extract_count=1)
        self.assertEqual(result["content"], "a" * 10000)
        self.assertNotIn("cut", result)

    def test_raised_limit(self):
        [result] = search("a" * 10001, extract_count=1, extract_max_chars=20000)
        self.assertEqual(result["content"], "a" * 10001)
        self.assertNotIn("cut", result)

    def test_limit_of_each_page(self):
        results = search("aaaa", "bbbb", "cc", extract_count=3, extract_max_chars=3)
        self.assertEqual([r["content"] for r in results], ["aaa", "bbb", "cc"])
        self.assertEqual(["cut" in r for r in results], [True, True, False])

    def test_limit_counts_the_compact_text(self):
        page = f"[docs](https://example.com/{'a' * 10000})"
        [result] = search(page, extract_count=1)
        self.assertEqual(result["content"], "[docs]")
        self.assertNotIn("cut", result)

    def test_snippet_has_no_limit(self):
        [result] = search("[a](b)", extract_max_chars=1)
        self.assertEqual(result["snippet"], "[a](b)")


class CompactTest(unittest.TestCase):
    def test_link_targets(self):
        for page, want in {
            "[Home](/)[Blog](https://example.com/blog)": "[Home][Blog]",
            '[a](https://example.com "title")': "[a]",
            "[a](https://example.com/b_(c)) d": "[a] d",
            "[`connect()`](https://example.com)": "[`connect()`]",
            "[[1]](#cite)": "[[1]]",
            "x[](#anchor)y": "xy",
            "![chart](https://example.com/a b.png)": "![chart]",
            "[![](a.png)](https://example.com)z": "z",
            "[![logo](a.png)GitHub](https://example.com)": "[![logo]GitHub]",
            "<https://example.com>": "<https://example.com>",
            r"see \[1, p. 4](draft) end": r"see \[1, p. 4](draft) end",
        }.items():
            with self.subTest(page):
                self.assertEqual(content(page), want)

    def test_blank_runs(self):
        self.assertEqual(content("\n\na\n\n\n \t\n  b\nc\n\nd\n"), "a\n\n  b\nc\n\nd")

    def test_code(self):
        for page in (
            "run `handlers[name](event)` now",
            "``a ` [b](c)`` d",
            "```js\nhandlers[name](event)\n\n\n\nend\n```",
            "- ~~~\n  a[0](b)\n  ~~~\n- end",
            "```\na[0](b)",
        ):
            with self.subTest(page):
                self.assertEqual(content(page), page)

    def test_link_after_code(self):
        self.assertEqual(content("```\na[0](b)\n```\n[c](d)"), "```\na[0](b)\n```\n[c]")

    def test_code_span_is_not_a_fence(self):
        block = "```\na[0](b)\n```"
        for line in ("```npm ci``` first", "- ```` ``` ```` opens a block"):
            with self.subTest(line):
                self.assertEqual(
                    content(f"{line}\n\n{block}\n[c](d)"), f"{line}\n\n{block}\n[c]"
                )


if __name__ == "__main__":
    unittest.main()
