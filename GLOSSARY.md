# Yapper Team Cloud

The team side of Yapper: dictations and items people capture, grouped into projects, and the memory, daily reports and overviews built from them. Terms are given as 中文 / English, matching [docs/design/copy.md](docs/design/copy.md).

## Language

### Grouping and access

**项目 / Project**:
The one container that decides who can see a dictation's work content, an item or a note. Every project has an owner and exactly one visibility.
_Avoid_: 团队空间 (for this meaning), workspace, folder

**公开项目 / Public project**:
A project every team member can see and write to.
_Avoid_: 团队项目, shared project

**邀请制项目 / Invite-only project**:
A project only its owner and the members they invited can see; each invitee can view or edit.
_Avoid_: 共享项目, shared project

**私有项目 / Private project**:
A project no member but its owner can see. Like everything private here, it is private from other members, not from the admin console.

**未归类 / Unassigned**:
Where a dictation or item lives when it belongs to no project; no other member can see it.
_Avoid_: 未归纳, 不纳入记忆, excluded, inbox

**移动 / Move**:
Putting a dictation or an item into another project or into Unassigned. The only way to take something out of a project short of deleting it.
_Avoid_: 撤回, retract, 不纳入团队动态, exclude

**管理后台 / Admin console**:
The team admin's own place in the web portal, which sees every member's data. Everywhere else (the apps, the member pages, MCP) an admin is an ordinary member.
_Avoid_: 管理员权限 (as if it applied everywhere), admin mode

**定向分享 / Direct share**:
Giving specific people access to one item, whatever project it is in.
_Avoid_: 共享项目 (that is an invite-only project)

### Choosing a project on this computer

**当前项目 / Current project**:
The project new dictations, voice notes and recordings go into right now on this computer; it stays until something changes it, including across restarts.
_Avoid_: active project, 默认项目 (for this meaning)

**应用指定项目 / Default project by app**:
A project (or Unassigned) fixed to one app; switching to that app always makes it the current project.
_Avoid_: App 黑名单, excluded app

**上次项目 / Last project for an app**:
The project last picked while a given app was in front; used when that app has no default project and the setting is on.

### What gets captured

**听写 / Dictation**:
One spoken take turned into text. Its text and audio belong only to the speaker, whatever project it is in.
_Avoid_: take (outside the Dictation Lab), 语音记录

**事项 / Item**:
A unit of work (bug, task, note) that lives in a project or in Unassigned. Items stay private to their owner by default until shared within the project (or directly shared with specific members).
_Avoid_: card, ticket

**项目内共享 / Shared in project**:
An owner's per-item choice to make an item in a project visible to that project's members (and included in the project's memory, daily report and overview), following the project's access. Moving an item to another project or Unassigned resets it to private.

**项目笔记 / Project note**:
A note an agent saved into a project. It counts toward the project overview like dictations and items do.
_Avoid_: memory note, team note

### What the team reads

**项目日报 / Project daily report**:
The day's work in one project, written from its dictations and items; a project owner turns it on.
_Avoid_: 团队日报, team daily report

**项目全景 / Project overview**:
The standing picture of one project: what is moving, what was decided, what is still at risk; a project owner turns it on.
_Avoid_: 团队全景, mental model (in user-facing talk)
