"""Contract of the documentation link check."""
import unittest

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

    def test_the_pull_request_template_links_from_the_pull_request(self):
        files = {".github/pull_request_template.md": "[a](../blob/main/CLA.md) [b](../blob/main/gone.md)"}
        self.assertEqual(self.check(files, {"CLA.md"}), [".github/pull_request_template.md:1: ../blob/main/gone.md"])


if __name__ == "__main__":
    unittest.main()
