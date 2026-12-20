# Changelog

本文件记录 `github.com/dorokuma/pi-extensions/go/pi-emphasis` 的版本变更，格式遵循 [Keep a Changelog](https://keepachangelog.com/)，发版规范遵循仓库根目录 [AGENTS.md](../../AGENTS.md)。

## [Unreleased]

## [0.1.3] - 2026-12-20

### Fixed

- **粗体裸邮箱闭合后紧贴 `@domain` 尾巴的伪 mailto**：`moveCloseBehindMarker` 将粗体闭合转义移到 `**`/`__` 标记之后时，若其后紧贴 `@domain` 延续段（如 `**a@b.c**@d.e`）或衔接下一裸邮箱的孤立 `@`/`-`/`_` 链，现通过共享 `bareEmailTailLen` 将闭合转义继续延后到尾巴之后（必要时并入 carry 延后至链尾邮箱之后），避免宿主 `markedInlineURL` 将 `\x1b[39m@d.e` 误识别为 `mailto:39m@d.e`。

## [0.1.2] - 2026-12-18

### Fixed

- **H1 标题胶囊的下划线**：`pill()` 现先写 `\x1b[24m` 关掉 H1 继承的下划线，`headingPills` 在胶囊后仍有标题文本时再于 reopen 补回 `\x1b[4m`（仅 H1；H2–H6 与行尾胶囊不产生 reopen）。
- **链接与自动链接的 ANSI 保护**：引用链接 `[label][ref]`、尖括号自动链接、裸 URL（`http://` `https://` `ftp://` `www.`）与裸邮箱现按整体受保护 span 处理，不再向其中注入转义；裸邮箱按贪婪邮箱形串整体保护（宿主 `markedInlineURL` 的 `(?![-_])` lookahead 会因转义落入域名与右侧 `-`/`_` 之间而翻转，造出伪 autolink；待搬运转义现延后到邮箱紧随的 `-`/`_` 连续段与其后的 `@` 延续段之后——两个裸邮箱仅由 `-`/`_` 分隔时，carry 不再贴到第二个邮箱左侧，宿主不会把转义尾造成 `mailto:208m@e.f` 之类的伪 mailto；三个及以上裸邮箱以孤立 `@` 衔接时，孤立 `@` 逐字写出、carry 继续延后到链尾邮箱之后，同样不产生伪 mailto——保留原始边界字节；宿主不链接时逐字原样即与宿主一致），并保证任何 SGR 转义不紧贴裸邮箱左侧、裸 URL 右侧到下一个空白之间不出现转义（必要时丢弃 close；未闭合粗体以裸 URL 结尾时不追加关闭转义，邮箱路径仍将 close 落到 `**`/`__` 标记之后）；URL 保留成对括号并剥离尾部 `~`，引用标签允许前导空白但拒绝纯空白；CommonMark 词内 `__` 不再被当作粗体分隔符，动作胶囊改写后仍按当前正文位置识别分隔符。

## [0.1.1] - 2026-11-24

### Fixed

- **标题行内 `[[Word]]` 胶囊渲染**：标题行中非行内代码/可解析链接的 `[[Word]]` 现按正文规则渲染为胶囊，并在胶囊后仍有字符时自动恢复标题粗体与前景色（主题切换时同步重建缓存）；行内代码与链接中的 `[[…]]` 保持原样。

## [0.1.0] - 2026-11-19

首次正式发布。Go port of [johnlindquist/pi-emphasis](https://github.com/johnlindquist/pi-emphasis) v0.2.0：助手回复的纯展示强调渲染——`[[Word]]` 彩色图标胶囊、标题/行首标签图标、粗体/箭头/对勾/树线主题着色，以及 TUI 模式下的 `reply_style` 系统提示词注入。

### Added

- 完整移植上游强调渲染能力：7 类胶囊词表、同义词归一、`ContextWords`、PUA 自有图标优先，以及 TUI 模式下的 `reply_style` 引导注入（可通过 `PI_EMPHASIS_GUIDANCE=0` 关闭）。

### Changed

- **针对 `pig 0.7.0+1.5.0` 的兼容与安全增强**：
  - 词表按上游顺序确定性输出，`ReplyGuidance()` 输出稳定；
  - 对齐 CommonMark 与宿主 Markdown 的围栏与行内链接/图片/LaTeX/HTML 标签保护逻辑，避免链接内部被注入 ANSI 转义破坏渲染，并增加单行 8192 字节护栏；
  - 统一从左到右扫描粗体、`[[pill]]`、状态符号与树线，保持粗体字重与前景色并在无面板背景主题下自动回退反显胶囊；
  - 修复大写/Unicode 折叠边界导致的截断问题及无图标动作回调的冗余空格问题；
  - 引入线程安全与指纹驱动的主题缓存失效机制，支持 `PI_EMPHASIS_COLOR`（无效 token 安全回退）与 `PI_EMPHASIS_ROUND_CAPS` 切换以及 TUI/非 TUI 会话切换清理。
