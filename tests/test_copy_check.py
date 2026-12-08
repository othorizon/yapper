import importlib.util
from pathlib import Path
import unittest

_ROOT = Path(__file__).resolve().parents[1]
_SPEC = importlib.util.spec_from_file_location("copy_check", _ROOT / "tools" / "copy-check.py")
assert _SPEC and _SPEC.loader
copy_check = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(copy_check)


class CopyCheckTests(unittest.TestCase):
    def test_catches_keychain_regression_5797ca95(self) -> None:
        self.assertIn(
            "Keychain",
            copy_check.check_copy_line(
                "skills/blurt/recorder/macos/Sources/BlurtApp/Resources/en.lproj/Main.strings",
                '"storage.key" = "Saved in Keychain.";',
            ),
        )
        self.assertIn(
            "钥匙串",
            copy_check.check_copy_line(
                "skills/blurt/recorder/macos/Sources/BlurtApp/Resources/zh-Hans.lproj/Main.strings",
                '"storage.key" = "保存在钥匙串中。";',
            ),
        )

    def test_catches_copy_md_spoken_negatives_52c8afbd(self) -> None:
        for word in ("也能连", "都能连", "插着电", "没有发送", "没人及时回应", "先关掉试试"):
            hits = copy_check.check_copy_line("web/apps/desktop/src/locales/zh-Hans.json", f'"k": "{word}"')
            self.assertIn(word, hits)

    def test_catches_glossary_avoid_terms(self) -> None:
        for word in ("团队日报", "团队全景", "团队项目", "共享项目", "未归纳", "App 黑名单", "不纳入记忆", "不纳入团队动态"):
            hits = copy_check.check_copy_line("web/apps/admin/src/locales/zh-Hans.json", f'"k": "{word}"')
            self.assertIn(word, hits)

    def test_phone_exemption_for_this_mac(self) -> None:
        self.assertEqual(
            copy_check.check_copy_line("apps/ios/Localizable.xcstrings", '"v": "连接这台 Mac"'),
            [],
        )
        self.assertIn(
            "这台 Mac",
            copy_check.check_copy_line("web/apps/desktop/src/locales/zh-Hans.json", '"v": "连接这台 Mac"'),
        )

    def test_product_name_in_status(self) -> None:
        self.assertIn(
            "product name in status",
            copy_check.check_copy_line("web/apps/desktop/src/locales/zh-Hans.json", '"k": "未经 Yapper 测试"'),
        )
        self.assertEqual(
            copy_check.check_copy_line("web/apps/desktop/src/locales/zh-Hans.json", '"k": "欢迎使用 Yapper"'),
            [],
        )

    def test_rejects_inline_chinese_in_portal_tsx(self) -> None:
        for line in (
            "  <button>分享</button>",
            '  <a href="https://example.com">打开文档</a>',
            "  const u = 'https://example.com'; const label = '保存';",
            "  {/* note */} <b>保存</b>",
            "  /* note */ <button>保存</button>",
            "  */ <button>保存</button>",
        ):
            with self.subTest(line=line):
                err = copy_check.check_portal_inline_line("web/apps/admin/src/App.tsx", line)
                self.assertIsNotNone(err)
                self.assertIn("web/apps/admin/src/locales/{en,zh-Hans}.json", err)

    def test_allows_comments_and_tests_in_portal(self) -> None:
        self.assertIsNone(copy_check.check_portal_inline_line("web/apps/admin/src/App.tsx", "  // 中文注释"))
        self.assertIsNone(copy_check.check_portal_inline_line("web/apps/admin/src/App.tsx", "  const x = 1; // 说明"))
        self.assertIsNone(copy_check.check_portal_inline_line("web/apps/admin/src/App.tsx", "  const u = 'https://example.com'; // 说明"))
        self.assertIsNone(copy_check.check_portal_inline_line("web/apps/admin/src/App.tsx", "  {/* 仅 JSX 注释 */}"))
        self.assertIsNone(copy_check.check_portal_inline_line("web/apps/admin/src/App.tsx", "  /* 多行注释开始"))
        self.assertIsNone(copy_check.check_portal_inline_line("web/apps/admin/src/App.tsx", "   * 多行注释说明"))
        self.assertIsNone(copy_check.check_portal_inline_line("web/apps/admin/src/i18n.test.ts", "expect(s).toBe('项目');"))


if __name__ == "__main__":
    unittest.main()
