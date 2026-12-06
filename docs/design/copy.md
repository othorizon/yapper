# Writing Yapper's copy

Every word a user sees: the Mac app (`*.lproj/*.strings`, `*.stringsdict`), the desktop app (`web/apps/desktop/src/locales/*.json`), the
shared web catalogs (`web/packages/review/src/locales/*.json`, `web/packages/i18n/src/common/*.json`, `web/apps/overlays/src/locales/*.json`),
the Team Web Portal (`web/apps/admin/src/`), the phone apps (`apps/android/**/strings.xml`, `apps/ios`), the README, the site and release notes.
English and Chinese are equals. Read this before writing or changing any of them, and give it to any agent that will.

## The standard

Write like macOS System Settings, the iPhone and Figma, not like an assistant explaining itself. Copy that reads as AI-written fails, however
correct it is. The test: someone who has never used Yapper reads the line once, at normal speed, and knows what to do. If they have to stop, read
it again or work out a word, it fails. (Founder, 2026-11-25: 「不要用奇怪的、没人听过的、不常用的、听到了会觉得一愣的需要思考的方式和口吻」.)

How Apple and Figma do it:

- **Say what it does for the person, not how it works.** 「改用内置麦克风可避免丢失开头的话。」, not the Bluetooth delay, the fallback order and the
  default device. The order of steps, file formats, what is cached, which engine runs first: leave them out, or put them in the guide.
- **One idea per sentence, one or two sentences per place.** A line under a setting is one sentence. The text behind an ⓘ button is at most two
  sentences: about 60 Chinese characters, or 30 English words. More than that means the setting is too complicated or the options need better
  names: fix the labels first, and cut the text.
- **No text is the best text.** A row whose title says it all has no line and no ⓘ. Never repeat the title, the options or a nearby line.
- **A choice explains itself.** Each option's name says what it does; the ⓘ is not a list of options.
- **Use Apple's sentence shapes.** 若要…，请… · 打开后，… · 关闭后，… · 允许 App 访问… · 前往「系统设置 > …」 · 无法…。请… . In English: "To …, …" ·
  "When this is off, …" · "Allow … to …" · "Can't …. Try …". On macOS, `python3 tools/apple-copy.py <word> …` prints how macOS says it, in both
  languages, from the Mac you are on (skip on Linux/Windows). Look before inventing a sentence. Read it, don't copy it into the repository.
- **Complete, ordinary sentences.** No clause piled on clause with 顿号 and 分号, no brackets inside brackets, no telegraphic fragments, no dash
  asides. Write 也, 会, 可以 where a person would; drop 的话, 其实, 帮你, 先…再…接着… chains.
- **Nothing about Yapper's character.** It doesn't think, notice, remember, hear, wait for you or help. State the result.

- **Labels** are nouns or short noun phrases: 中转地址, 公共连接服务, 云端润色（可选）. A switch's label names the thing, not what happens
  when it's on.
- **States** use the standard words: 已就绪, 使用中, 已连接, 未设置, 未经测试 (Ready, In Use, Connected, Not set, Not tested).
- **Descriptions** are one short sentence of common words: 系统自带，无需下载。 完成后自动启用。
- **Errors** say the problem, then the action: 无法直连。请在电脑上设置自建中转。
- **Privacy & storage** state the plain fact of where data goes (never vague reassurance): 听写、截图、语音备注和录屏会保存到团队云存储，团队管理员可以查看。

**Terms:**

- **Use words people already use, one per concept.** No coined terms and no metaphors. A word that works in a chat or a design doc is not a UI
  term: 牵线 explained the go-between in conversation, but in the app it's 公共连接服务. A design doc's working name ("go-between") stays in the
  code and the docs.
- **No product name inside status or error text.** 未经测试, not 未经 Yapper 测试 (or legacy 未经口喷鸡测试).
- **Never:** 这台 Mac (use 本机, or leave it out); counts phrased as 有 5 个 (write 已下载 5 个); fillers (好了, 换上, 认得, 都会, 再加, 随手,
  递给, 就出字); anthropomorphic lines about the system; 一键, 赋能, 丝滑, seamless, supercharge, unleash, magic.
- **Say who or what, never where from the reader's side.** Name the device or the place: 「%@ 断开了连接。」, not 「%@ 那边断开了连接。」;
  「对方屏幕」, 「本机」, not 「那边」「这边」「你这边」「那里」. In English, the device is the subject: "%@ ended the connection.", not "Someone
  at %@ ended the connection.". (Founder, 2026-11-21: 「那边」 reads like chat, not like an app.)
- **Write the Chinese, don't translate the English.** An English sentence carried over word for word reads wrong in Chinese (and the other
  way round). Write each language as its own short sentence, the way System Settings says it in that language.
- **Written negatives, not spoken ones.** 无法连接 %@, 未发送, 未及时回应, 适用于任何网络, not 连不上 %@, 没有发送, 没人及时回应, 都能连 / 也能连;
  此 / 该 for 这个 / 那个 (此链接已过期, 该网络不允许直连); 接通电源时, not 插着电时.
- **Quality:** never state error counts or error rates. Say it as a level, or a positive word (识别更准), or not at all.
- **Global first:** examples lead with globally known apps (Slack, Notion, Claude). Chinese apps can be among them.

## The judge

Whoever writes copy does not decide that it is good. A separate agent that did not write it reads it as a user would
([.claude/agents/copy-judge.md](../../.claude/agents/copy-judge.md)), and the round repeats until it finds nothing serious:

1. The writer changes the strings and gives the judge the list: every changed string, zh and en, with where it appears.
2. The judge reports each problem as **serious** or **minor**, with the words that make a reader stop. It suggests a direction, and does not edit.
3. The writer fixes every serious one, and the minor ones worth it. A finding the writer disagrees with is answered in writing with the reason,
   for the next judge to see.
4. A **new** judge, with no memory of the last round, reads the changed strings again. Stop when a judge finds no serious problem; if three
   rounds don't get there, list what is left for the founder.

Always: before a pull request that adds or rewords user-facing strings. Before a release, the judge reads everything that changed since the last
release (`python3 tools/copy-check.py v<last release>`), and the founder reads the list of changes before it ships.

## Before you send it

1. Run `python3 tools/copy-check.py`. It prints every user-facing string your branch adds or changes, in each language (Mac `.strings` and
   `.stringsdict`, the desktop & web locale JSONs, Android `strings.xml`, iOS `.xcstrings`), and fails on the banned words above.
   `tests/test_ui_copy.py` runs the same banned-word check over every current string, so CI fails on them too.
   If you also change strings in the Team Web Portal (`web/apps/admin/src/`), include those diffed strings in the judge's input as well.
2. Read every line it prints, in both languages. Cut each one: shorter, more common words, no explaining.
3. Where an older string already said it well, reuse it rather than writing a new one.
   For a new one, see how macOS says it first (`python3 tools/apple-copy.py` when on macOS).
4. Have the judge read it (above), and repeat until nothing serious is left.
5. Before a release, run `python3 tools/copy-check.py v<last release>` and read the whole list once more: agents write most strings, and a
   reader who sees them all together catches what each change alone didn't.

## Agreed terms

| Concept | 中文 | English |
|---|---|---|
| Yapper's public go-between (remote-go-between.md) | 公共连接服务 | Public connection service |
| The user's own relay | 自建中转 | Own relay |
| Taking the computer from another device (the card's button) | 接管 | Take Over |
| The relay address field | 中转地址 | Relay Address |
| Connection paths | 同一网络 · 直连 · Tailscale · 虚拟局域网 · 自建中转 · 公共连接服务 | Same network · Direct · Tailscale · Virtual network · Own relay · Public connection service |
| One computer driving another (remote-desktop-viewer.md) | 电脑 · 添加电脑 · 打开窗口 · 连接 · 移除 | Computers · Add Computer · Open Window · Connect · Remove |
| A computer's state in that list (sentence case: a state line, not a label) | 已连接 · 可连接 · 离线 · 需要自建中转 · 中转无响应 | Connected · Available · Offline · Needs its own relay · Relay not responding |
| That row's button and tooltip when it needs its own relay | 重试 · 从这个网络无法直接连到 X。请在 X 上打开 Yapper 设置 → 远程控制，填写中转地址。在同一网络下不需要中转。 | Try Again · X can't be reached directly from this network. On X, open Yapper Settings → Remote Control and set a relay address. On the same network, no relay is needed. |
| Add Computer's two ways in, and the digits step (the joining side confirms first, then the computer: 2026-11-26) | 同一网络 · 其他网络 · 核对 X 上的数字 · 如果 X 显示相同的数字，请点「配对」。 · 请在 X 上点「允许」。 | On this network · On another network · Check the Digits on X · If X shows these digits, click Pair. · Click Allow on X. |
| The same on a phone's card | 核对 X 上的数字 · 如果 X 显示 123456，请轻点「配对」。 · 等待电脑确认 · 请在 X 上点「允许」。 | Check the Digits on X · If X shows 123456, tap Pair. · Waiting for your computer · Click Allow on X. |
| When the pairing code on screen gives way to a new one (the Mac renews it; the desktop app's expiring code says 还剩 1:40) | 1:40 后更换二维码 | New code in 1:40 |
| The viewer, when the public connection service finds no direct path | 无法直连。请在对方电脑上设置自建中转。 | Can't connect directly. Set up your own relay on the other computer. |
| The viewer's controls | 屏幕 · 按键发往远端 · 跟着远端指针换屏 · 在新窗口中打开 | Display · Keys to Remote · Follow the Pointer · Open in New Window |
| The release hint | 按 ⌃⌘ 交还键盘和鼠标 (Windows/Linux: Ctrl+Alt) | Press ⌃⌘ to release the keyboard and mouse |
| The feature, its main-window page with every paired device, and the Settings pane with its options (Home's row, the sidebar, the menu bar's row); on the Mac one key, `feature.phone` (2026-11-20, was 手机和电脑) | 远程控制 | Remote Control |
| That page's empty lists | 还没有配对的设备 · 还没有添加电脑 | No devices paired yet · No computers added yet |
| Settings → 远程控制's first row, the way to the page (nothing paired · paired) | 还没有配对的设备 · 添加设备… · 已配对 2 台设备 · 查看设备 | No devices paired yet · Add Device… · 2 devices paired · Show Devices |
| Settings → 远程控制's sections | 本机 · 其他网络 | On this Mac · Other networks |
| A new device asking the host for a yes | 允许 %@ 控制本机？ · %@ 显示相同的数字时才允许。 · 不允许 · 允许 | Allow %@ to control this Mac? · Allow only if %@ shows the same digits. · Don't Allow · Allow |
| Its two groups: what controls this computer · what this computer controls | 能控制本机的设备 · 本机可控制的电脑 | Devices That Can Control This Computer · Computers You Can Control |
| Pairing a new phone or computer on the host | 添加设备… · 拷贝链接 | Add Device… · Copy Link |
| The text form of the pairing code | 配对链接 | Pairing link |
| The viewer's ⋯ menu | ⌘ 当作 Ctrl · 共享剪贴板 | Use ⌘ as Ctrl · Share Clipboard |
| Picture quality (as on the phone) | 画质：自动 · 清晰 · 均衡 · 省流量 | Quality: Auto · Sharp · Balanced · Data Saver |
| The phone's two keyboards | 文字 · 电脑键盘 | Text · Computer |
| Which way the phone's screen is turned | 屏幕方向 · 自动 · 竖屏 · 横屏 | Orientation · Auto · Portrait · Landscape |
| The Android app's updates | 更新 · 检查更新 · 自动检查更新 · 安装 | Updates · Check for Updates · Check Automatically · Install |
| Items not in a project | 未归类 | Unassigned |
| Card tabs | 当前 / 历史 | Current / History |
| A double tap of a key (Fn to send, ⇧, ⌘) | 双击 | double-tap |
| One dictation (the thing in History; "take" stays inside the Dictation Lab) | 听写 | dictation |
| Brand slogan (untranslated in both languages) | You yap. We type. | You yap. We type. |
| Team Cloud workspace & sign-in (team-cloud.md) | 团队空间 · 服务器地址 · 登录团队账号 · 在浏览器中登录 · 请在浏览器中完成登录 · 退出登录 | Team Workspace · Server Address · Sign In to Your Team · Continue in Browser · Finish in your browser… · Sign Out |
| Team Cloud archival notice | 听写、截图、语音备注和录屏会保存到团队云存储，团队管理员可以查看。 | Dictations, snaps, voice notes and recordings are saved to your team’s cloud storage, where your team admin can see them. |
| Cloud storage & sync states | 云存储 · 云同步 · 立即同步 · 同步中… · 同步失败 · 重新同步 | Cloud Storage · Cloud Sync · Sync Now · Syncing… · Sync failed · Retry Sync |
| Copy instruction blocked by cloud sync | 正在同步到云端，完成后可复制。 · 云端同步失败，请重新同步后再复制。 | Syncing to the cloud. You can copy once it finishes. · Cloud sync failed. Sync again before copying. |
| Cloud item scopes & sharing | 全部 · 我的 · 共享给我 · 共享 · 已共享 · 来自 %@ | All · Mine · Shared with Me · Share · Shared · Shared by %@ |
| Project visibility (owner's choice, GLOSSARY.md) and its confirmation; proposed in #7, pending the copy judge | 可见性 · 公开 · 邀请制 · 私有 · 要更改「%@」的可见性吗？ · 已有 %d 条内容将对更多人可见。 · 更改 · 还没有邀请成员。 | Visibility · Public · Invite Only · Private · Change who can see “%@”? · %d existing entries will be visible to more people. · Change · No one invited yet. |
| Sidebar group of projects other members own that you can see (was 共享项目 · Shared Projects); proposed in #7, pending the copy judge | 其他成员的项目 | Teammates’ Projects |
| Sharing permissions & read-only banner | 可查看 · 可编辑 · 共享给你 · 仅可查看 | Can View · Can Edit · Shared with you · View only |
| Member’s hidden team words (Team Web Portal) | 我隐藏的团队词 · 恢复 | Hidden Team Words · Restore |
| Account, quota & MCP settings | 账号 · 用量与额度 · MCP 访问 · 新建 MCP 令牌 · 服务地址 | Account · Usage & Quota · MCP Access · New MCP Token · Endpoint |
| Recording split toggle & default | 拆成多条事项 · 拆分 · 默认拆成多条事项 | Split into multiple items · Split · Split into multiple items by default |
| Full recording sync & private bar | 同步完整录屏 · 原录屏 · 仅自己可见 · 录屏时间轴 | Sync full recordings · Original recording · Only visible to you · Recording timeline |
| Dictation history re-recognition & comparison dialog | 重新识别 · 正在获取录音… · 正在重新识别… · 当前内容 · 新结果 · 已改正 · 新结果与当前内容相同。 · 不替换 · 替换 · 识别详情 · 之前 · 本次 · 润色前原文 · 识别方式 · 整段 · 分 %d 段 | Transcribe Again · Downloading recording… · Transcribing… · Current Text · New Text · Corrected · Same as current text. · Keep Current · Replace · Details · Current · New · Before polish · Method · Whole recording · Split into %d parts |

Add to this table whenever a new concept reaches the UI.
