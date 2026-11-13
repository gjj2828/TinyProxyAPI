# TinyProxyAPI 项目约定

## 概述

Windows 下的 LLM API 代理。Go + `lxn/walk` 系统托盘，转发 OpenAI / Anthropic 协议端点。
语言遵循全局 AGENTS.md：文档与注释用中文，commit message 用 Conventional Commits 英文格式
（`feat` / `fix` / `build` / `docs` / `chore`，已有历史即如此）。

## 构建：`icacls` 那一步不能删

`build.ps1` 结尾的 `icacls TinyProxyAPI.exe /setintegritylevel M` 是**功能性代码，不是可选项**。
删掉它，托盘图标在沙箱工作区内构建时必然失效。

- 原理：`IL = min(调用者 IL, 文件 IL)`，exe 继承工作区的 Low 标签 → Low IL 进程受 UIPI 限制
  → `Shell_NotifyIcon` 失败（`GetLastError() == 5`）。
- `/setintegritylevel` 只改 SACL 里的完整性 ACE，不动 DACL，因此不影响沙箱写入边界。
- **不要去改目录本身的标签**——那会破坏沙箱边界，且下次会话可能重新传播。
- 该步骤需要 Medium IL，必须在普通 PowerShell 里执行；在 DSH 工具通道里 `icacls` 会报
  `Access is denied`。脚本已做检测并给出警告，不要把这句警告当作噪音删掉。
  （该拒绝只出现在低完整性/写受限的 shell，如 workspace-write 沙箱里；
  全权限（Medium IL、无沙箱降级）的会话中 icacls 正常成功。）

## 两个不同的完整性级别问题，别混淆

它们对象不同、根因不同，`build.cmd` 的注释里专门标注了这点：

| | 对象 | 机制 | 表现 |
|---|---|---|---|
| 构建产物 | 跑起来的 **exe** | `IL = min(user, file)` | 托盘图标创建失败 |
| 构建脚本 | 被加载的 **ps1 文件** | PowerShell 判定 Low 标签文件为「非本地」→ `RemoteSigned` 要求签名 | `未对文件 build.ps1 进行数字签名` |

已实测确认：同一个 Low IL 进程，运行 Medium 标签的系统 `.ps1` 正常，
Low 标签的则被拒——**文件标签是唯一变量，与进程 IL 无关**。

因此 `build.cmd` 这个 wrapper 不可删：批处理文件不受 PowerShell 执行策略约束，
它用 `-ExecutionPolicy Bypass` 加载 `build.ps1`。顺带一提，`Unblock-File` 在这里无效
（只清 `Zone.Identifier`，而这些文件本来就没有该数据流）。

`%TEMP%` 下的文件同样带 Low 标签，不只是工作区。

## README 必须与构建脚本同步

`README.md` / `README_EN.md` 的「快速开始 → 运行」写的是构建入口。
改动 `build.ps1` 或 `build.cmd` 的调用方式时，**两个 README 都要同步更新**，
否则会给出用户跑不通的命令。中文改完记得改英文版。

## Worktree 与并行验收

开发新特性与跑验收实例的规则，目的是**绝不影响日常在用的那个进程**。

- **新特性一律先进 worktree**，位置 `<repo>/.worktrees/<特性名>`（`.gitignore` 已忽略整个目录）。
  构建与验收都在 worktree 的产物上做，不碰主工作区。
- **端口固定分配**：`:3178` 永远归日常在用的主实例，worktree 验收从 `:3179` 起按需递增。
  启动前 `netstat -ano | findstr :<端口>` 确认没被占。抢已占用端口是被禁止的——端口冲突时
  程序会弹「启动失败」模态框（正文：端口 <addr> 已被占用，程序可能已经在运行），
  写一行 `server error` 日志后直接退出（`os.Exit(1)`）；退出发生在创建托盘图标
  之前——不留第二个托盘图标，旧版「图标在、其实没监听」的假运行问题也随之消除。
- **验收配置从主工作区拷真配置**：worktree 首次启动自动生成的是 `config.toml.example`
  模板（里面只有三对假 key 的平台），没法验收。启动前把主工作区的 `config.toml`
  拷到 worktree 根目录，**只改 `[server]` 的 `addr`**，其余一律不动。
  **改端口不要用 `Get-Content` / `Set-Content` 管道**：默认编码不是 UTF-8，会把中文
  注释写成无效 UTF-8，程序启动即弹「配置加载失败」（`toml: invalid UTF-8 character
  in comment`，模态对话框卡住整个启动，且不写任何日志）。用显式 UTF-8 读写：

  ```powershell
  $t = [IO.File]::ReadAllText($src, [Text.Encoding]::UTF8).Replace('addr = ":3178"', 'addr = ":3179"')
  [IO.File]::WriteAllText($dst, $t, (New-Object Text.UTF8Encoding($false)))
  ```
- **state 与日志用 `TINYPROXYAPI_HOME` 隔离**：两个实例默认共享
  `~/.tinyproxyapi/state.json` 和 `~/.tinyproxyapi/logs/tinyproxyapi.log`，会互相覆盖
  窗口位置、日志 1MB 轮转时 rename 互相踩（报 `备份文件被占用`）。设置该环境变量即可
  把两者整体搬到指定目录（结构不变，目录不存在时程序自动创建）：

  ```powershell
  $env:TINYPROXYAPI_HOME = "$env:TEMP\tinyproxyapi\<特性名>"
  Start-Process .\TinyProxyAPI.exe
  ```

  放 `%TEMP%` 是因为**放在 worktree 里会污染 `git status`**：`.worktrees/` 忽略规则是
  相对主仓库匹配的，管不到 worktree 内部的相对路径（`home/` 会以 `?? home/` 出现）。
  确实想放进 worktree 的话，先 `printf 'home/\n' >> "$(git rev-parse --git-common-dir)/info/exclude"`。

  config 不用管：它按 exe 目录解析，worktree 里天然是独立的。
- **不得中断已在跑的实例**：不停旧进程、不改主工作区正在用的 `config.toml`。
  验收 = 多跑一个隔离实例，不是换一个跑。
- **构建入口不变**：worktree 里同样走 `build.cmd`（`icacls` 那步要在普通 PowerShell 里跑，
  理由见上一节）。

各路径的分工与降级链写在 `state.DefaultPath` 与 `logfile.DefaultDir` 的注释里。

## 端点相关

新增协议端点时注意：`allowed_keys` 必须是**顶层 key**，放在任何 `[table]` 之前。
写在 `[default]` 之后会被归入该表，而结构体没有对应字段 → 静默忽略 → 全部 key 被拒 → 401。
这个坑已经在两个 README 里标注，新增配置项时留意同类问题。
