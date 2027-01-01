"""Contract of the documentation link check."""
import tempfile
import unittest
from pathlib import Path

import check_doc_links


class DocLinksTest(unittest.TestCase):
    def check(self, files, existing):
        return check_doc_links.broken(files, lambda path: path.as_posix() in existing)

    def test_reports_missing_targets_relative_to_the_page(self):
        found = self.check({"cli/docs/cli.md": "See [guide](operations.md) and [ref](cli/pb.md#top) and [gone](missing.md)."},
                           {"cli/docs/operations.md", "cli/docs/cli/pb.md"})
        self.assertEqual(found, ["cli/docs/cli.md:1: missing.md"])

    def test_ignores_external_anchor_code_and_images_that_exist(self):
        files = {"README.md": "[a](https://example.test/x) [b](#top) [c](mailto:x@example.test)\n"
                              "`[d](nope.md)`\n```\n[e](nope.md)\n```\n![f](logo.png)\n"}
        self.assertEqual(self.check(files, {"logo.png"}), [])

    def test_marketing_root_links_are_site_routes(self):
        files = {"marketing/src/blog/post.md": "[p](/pricing/) [i](/#install) [img](/hero.webp) [g](/gone/)"}
        found = self.check(files, {"marketing/src/pages/pricing.astro", "marketing/src/pages/index.astro",
                                   "marketing/public/hero.webp"})
        self.assertEqual(found, ["marketing/src/blog/post.md:1: /gone/"])

    def test_every_package_has_a_readme_with_the_headings_in_order(self):
        good = "# x\n\n" + "".join(f"## {h}\n\ntext\n" for h in check_doc_links.HEADINGS)
        files = {f"{p}/README.md": good for p in check_doc_links.PACKAGES}
        self.assertEqual(check_doc_links.without_headings(files), [])
        files["cli/README.md"] = good.replace("## Settings", "## Options")
        files["relay/README.md"] = good.replace("## What it is\n", "")
        del files["edge/README.md"]
        self.assertEqual([line.split(":")[0] for line in check_doc_links.without_headings(files)], ["cli/README.md", "relay/README.md", "edge/README.md"])

    def test_a_changed_copy_of_the_brand_mark_is_reported(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            files = {"brand/public/favicon.svg": "icon", "docs/site/favicon.svg": "icon",
                     "brand/src/brand.ts": 'export const boatPath =\n  "M1 2 Z"\n'}
            files |= {copy: '<path d="M1 2 Z"/>' for copy in ("console/app/icon.svg", "admin/app/icon.svg")}
            for name, text in files.items():
                (root / name).parent.mkdir(parents=True, exist_ok=True)
                (root / name).write_text(text)
            self.assertEqual(check_doc_links.brand_copies(root), [])
            (root / "docs/site/favicon.svg").write_text("other")
            (root / "admin/app/icon.svg").write_text("<path/>")
            self.assertEqual([line.split(":")[0] for line in check_doc_links.brand_copies(root)],
                             ["docs/site/favicon.svg", "admin/app/icon.svg"])

    def test_the_site_menu_and_its_pages_agree(self):
        with tempfile.TemporaryDirectory() as directory:
            site = Path(directory, "docs/site")
            (site / "reference").mkdir(parents=True)
            (site / "docs.json").write_text(
                '{"navigation": {"groups": [{"pages": ["index", "gone", {"group": "More", "pages": ["reference/a"]}]}]}}')
            (site / "index.mdx").write_text("[a](/reference/a#x) [b](/nowhere)")
            (site / "reference/a.mdx").write_text("")
            (site / "lost.mdx").write_text("")
            self.assertEqual(check_doc_links.site_pages(Path(directory)), [
                "docs/site/lost.mdx: not in docs.json", "docs/site/docs.json: gone has no page", "docs/site/index.mdx:1: /nowhere"])

    def test_the_pull_request_template_links_from_the_pull_request(self):
        files = {".github/pull_request_template.md": "[a](../blob/main/CLA.md) [b](../blob/main/gone.md)"}
        self.assertEqual(self.check(files, {"CLA.md"}), [".github/pull_request_template.md:1: ../blob/main/gone.md"])


if __name__ == "__main__":
    unittest.main()
