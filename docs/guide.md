# Yapper user guide · 使用指南

[English](#english) · [中文](#中文)

## English

### Sign in

Open Yapper, enter the server address from your team administrator and sign in through your browser.
Yapper uses your team's speech, polish and translation models as soon as you sign in.

### Dictate and capture

| Action | macOS | Windows |
| --- | --- | --- |
| Dictate into the current text field | Fn | Right Alt |
| Take a snap | ⌥A | Alt+Shift+A |
| Record a voice note | ⌥V | Alt+Shift+V |
| Copy text from the screen | ⌥C | Alt+Shift+C |
| Translate text from the screen | ⌥T | Alt+Shift+T |
| Record the screen | ⌥R | Alt+Shift+R |

Place the cursor in a text field, hold the dictation key while speaking and release it to type.
Allow microphone access when asked. On macOS, allow Accessibility so Yapper can type in other apps.
You can change the keys in **Settings → Shortcuts**.

Select a project before capturing if you want to keep the recording or cards there. Otherwise, you can find
them under **Unassigned**. When you finish recording, choose whether to organize it into items or keep the video.
Organizing uses the team server. It receives speech, sampled frames and any cards you captured.
When you split a recording into items, each item with a start time gets a video clip. If you keep the recording as one
item, its clip covers the whole recording. People you share the item with can watch the clip.

### Review and hand off items

Open an item to check its text and attachments. After it syncs, press **⌘↩** on macOS or **Ctrl+Enter** on
Windows to copy its instructions. Paste them into your coding agent. Use the sharing controls on a project
or item to give a teammate access.

### Account and connection problems

If your session expires, sign in again. If you reach your speech or model quota, check your account or contact the team
administrator. After a connection failure, reconnect and retry. A failed recording can be retried from its row.

### Updating

Get the installer for your platform from [Yapper releases](https://github.com/othorizon/yapper/releases).

## 中文

### 登录团队账号

打开 Yapper，输入团队管理员提供的服务器地址，在浏览器中完成登录。登录后即可使用团队的语音识别、润色和翻译模型。

### 听写、截图和录屏

| 操作 | macOS | Windows |
| --- | --- | --- |
| 在光标处听写 | Fn | 右 Alt |
| 截图 | ⌥A | Alt+Shift+A |
| 录制语音备注 | ⌥V | Alt+Shift+V |
| 截图取字 | ⌥C | Alt+Shift+C |
| 截图翻译 | ⌥T | Alt+Shift+T |
| 录屏 | ⌥R | Alt+Shift+R |

把光标放在输入框里，按住听写键说话，松开后即可输入。首次使用时，请允许访问麦克风。macOS 还需要辅助功能权限才能在其他应用里输入。快捷键可在「设置 → 快捷键」中更改。

截图或录屏前可以先选项目。未选项目时，内容保存在「未归类」。结束录屏时，可以选择整理成事项或仅保存视频。整理时，语音、录屏画面和随录屏保存的卡片会发送到团队服务器。

拆成多条事项时，有起始时间的事项会附上对应的视频片段。只整理成一条事项时，片段包含整段录屏。共享事项后，同事可以观看其中的视频。

### 查看事项并交给 Agent

打开事项，核对文字和附件。同步完成后，在 macOS 按 **⌘↩**，在 Windows 按 **Ctrl+Enter**，即可复制指令并粘贴到编程 Agent。要让同事查看或编辑内容，可以共享项目或单个事项。

### 登录、额度和网络问题

登录过期后请重新登录。个人语音识别或模型额度用完时，可查看账号或联系管理员。网络中断后，请在恢复连接后重试。录屏整理失败时，可在该条录屏上重试。

### 更新

在 [Yapper 发布页](https://github.com/othorizon/yapper/releases)下载对应系统的安装包。
