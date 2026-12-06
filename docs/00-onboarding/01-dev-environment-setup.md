# 01 — Windows 本机开发环境与 Go 工具链全景搭建

> **所属阶段**：Stage 0（环境底座与思维切换）  
> **建议学习时长**：1.5 ~ 2 小时  
> **前置阅读**：[项目总入口 README](../../README.md)、[总体架构与技术选型](../design/00-master-architecture.md)、[本机 Docker 基础设施与端口规划](../design/03-infra-and-docker-design.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够在 Windows（PowerShell 5.1+）环境下从零完成 **Go 1.23+**、**VS Code（`gopls` + `Delve`）**、**`golangci-lint`** 与 **Docker Desktop（WSL2 内存合理配额）** 的完整安装与验收。
- [ ] 能够用 TS/Python 的包管理心智准确解释 `GOROOT`、`GOPATH`、`GOMODCACHE`、`GOPROXY`、`go.mod`、`go.sum` 和 `go.work` 各自的职责，不再被过时的网络教程误导。
- [ ] 能够独立初始化一个 Go 模块（Module），使用 `go run`、`go vet`、`go test` 跑通第一个程序，并在 VS Code 中命中 Delve 断点查看变量。
- [ ] 能够规避 Windows PowerShell 常见命令陷阱，并提前了解 Windows 下启用竞态检测（`-race`）所需的 C 编译器前置条件。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：前端与 Python 生态习惯把“格式化、包管理、编译、测试、静态检查、性能分析”拆给十几个第三方工具；而 **Go 把 90% 的工程能力收拢进了官方自带的 `go` 单一命令行工具中**，并且彻底告别了每个项目塞满几百 MB `node_modules` 的噩梦。

| 工程维度 | TypeScript / JavaScript（Node 生态） | Python 生态 | Go 工具链（核心心智） |
| :--- | :--- | :--- | :--- |
| **运行时与编译器** | Node.js（V8 解释/JIT 执行）+ `tsc` | CPython 解释器 | `go` 工具链直接编译为**单个独立二进制可执行文件（`.exe`）**，部署时目标机器无需装 Go |
| **项目依赖清单** | `package.json` | `pyproject.toml` / `requirements.txt` | `go.mod`（记录模块名、Go 版本与直接/间接依赖版本） |
| **依赖校验锁文件** | `package-lock.json` / `pnpm-lock.yaml` | `poetry.lock` / `uv.lock` | `go.sum`（记录每个依赖版本的加密哈希校验和，防篡改） |
| **依赖存放位置** | 每个项目目录下各自的 `node_modules/`（pnpm 用硬链接共享） | 每个项目各自的 `.venv/` 虚拟环境 | 全局共享只读缓存目录 `GOMODCACHE`（所有项目按版本共用一份，无需建虚拟环境） |
| **多包工作区（Monorepo）** | `pnpm-workspace.yaml` / npm workspaces | Poetry / uv workspaces | `go.work`（本地多模块联调工作区文件） |
| **代码格式化** | Prettier（需团队讨论配置） | Black / Ruff | `gofmt`（官方强制统一风格，零配置争论） |
| **静态代码检查** | ESLint + TypeScript strict | Ruff / Flake8 / Mypy | 内置 `go vet`（抓高危 Bug）+ 社区聚合器 `golangci-lint` |
| **单元测试与覆盖率** | Vitest / Jest | Pytest | 内置 `go test`（原生支持表格测试、基准性能测试、模糊测试与竞态检测） |
| **IDE 语言服务与断点调试** | `tsserver` + VS Code Node Debugger | Pylance + `debugpy` | `gopls`（官方语言服务器）+ `Delve (dlv)`（官方生态调试器） |

---

## 3. 核心原理深度剖析

### 3.1 为什么 Go 的环境概念看起来这么陌生？（先破除历史包袱）

刚接触 Go 时，你在网上搜教程经常会看到满屏的 `GOPATH`、`GOROOT`、`vendor`、`go get` 等名词，甚至有人要求你把代码放进 `C:\Users\你的名字\go\src\` 目录。**那是 Go 1.11（2018 年）之前的远古时代写法，现在已经彻底淘汰。**

现代 Go（Go 1.23+）只需要理清以下 5 个核心概念，用前端类比一秒就能看懂：

1. **Go 安装根目录（`GOROOT`）**：Go 编译器和标准库（如 `fmt`、`net/http`）的安装位置（通常在 `C:\Program Files\Go`）。类比于你安装 Node.js 的目录，**几乎永远不需要手动修改**。
2. **Go 工作目录（`GOPATH`）与模块缓存（`GOMODCACHE`）**：在现代 Go 中，你**可以把项目代码放在磁盘任意路径**（比如 `E:\workspace\golangExpert`）。`GOPATH`（默认 `%USERPROFILE%\go`）现在只干两件事：
   - `%GOPATH%\pkg\mod`（即 `GOMODCACHE`）：存放所有下载过的第三方库源码，类似 `pnpm store` 全局共享缓存；
   - `%GOPATH%\bin`：存放你用 `go install` 安装的命令行工具（如 `dlv`、`sqlc`、`golangci-lint`），类似 `npm install -g` 的全局 bin 目录。
3. **模块代理（`GOPROXY`）**：Go 下载第三方包默认直连 `proxy.golang.org`，国内网络经常超时。配置为 `https://goproxy.cn,direct` 就像给 npm 配置国内镜像源（`npmmirror`），其中 `,direct` 表示“镜像里找不到私有仓库时，再尝试直连源站”。
4. **语言服务器（`gopls`）与调试器（`Delve / dlv`）**：VS Code 本身不懂 Go 语法，它通过后台运行 `gopls`（Go Please 的缩写）实现跳转定义、自动补全、悬停类型提示；而按下 `F5` 打断点单步调试时，底层真正接管 Go 进程执行的是 `Delve`（命令行叫 `dlv`）。
5. **WSL2（Windows Subsystem for Linux 2）**：Windows 上的 Docker Desktop 底层实际上跑在一个轻量级 Linux 虚拟机（WSL2）里。因为 Docker 容器本身依赖 Linux 内核，如果不给 WSL2 设置内存上限，Windows 宿主机上的 `VmmemWSL` 进程可能会随着实验进行越吃越多内存；反之设置合理上限（在你的 32GB 机器上推荐 `10GB`，范围 `8GB`~`12GB`），就能同时丝滑运行 IDE、浏览器和全部中间件容器。

### 3.2 本机开发工具链与运行环境架构图

```mermaid
flowchart TB
    subgraph Dev["本机开发层（Windows 宿主机）"]
        Code["任意目录的项目代码<br/>含 go.mod / go.sum"]
        VSC["VS Code + Go 官方插件"]
        Gopls["gopls 语言服务器<br/>补全 / 跳转 / 重构"]
        Dlv["Delve (dlv)<br/>断点调试器"]
        Lint["golangci-lint + go vet<br/>静态质量门禁"]
        GoCLI["Go 1.23+ 工具链<br/>go run / go test / go build"]
    end

    subgraph Cache["依赖与分发层"]
        Proxy["GOPROXY<br/>https://goproxy.cn,direct"]
        ModCache["GOMODCACHE<br/>全局只读依赖缓存"]
        Bin["GOPATH/bin<br/>全局 CLI 工具目录"]
    end

    subgraph Docker["本机容器基础设施（Docker Desktop / WSL2，配额 10GB）"]
        Core["Profile: core<br/>PostgreSQL 16 (pgvector) + Redis 7"]
        MQ["Profile: mq<br/>Redpanda (Kafka) + Console"]
        Obs["Profile: observability<br/>OTel + Prometheus + Grafana + Jaeger"]
    end

    VSC --> Gopls
    VSC --> Dlv
    VSC --> Lint
    Code --> GoCLI
    GoCLI -- "首次拉取依赖" --> Proxy
    Proxy --> ModCache
    ModCache --> GoCLI
    GoCLI -. "go install 安装工具" .-> Bin
    GoCLI -- "Stage 2–4 通过 localhost 端口直连" --> Docker
```

### 3.3 一步步搭建与验收（Windows PowerShell 实战）

> **PowerShell 重要约定**：本仓库面向 Windows 学员，所有命令默认基于 **Windows PowerShell 5.1+**。请注意它与 Bash / Zsh 的三个核心差异：
> 1. PowerShell 5.1 **不支持 `&&`** 连接多条命令，请逐行执行或用分号 `;` 分隔；
> 2. 临时设置环境变量不是 `FOO=bar go run`，而是 `$env:FOO="bar"; go run .`；
> 3. PowerShell 中 `curl` 默认是 `Invoke-WebRequest` 的别名，发起标准 HTTP 请求请显式使用 `curl.exe`。

#### 步骤 1：安装 Go 1.23+ 并配置国内模块代理

**方式 A（推荐，使用 Windows 自带包管理器 `winget`）**：
```powershell
winget install GoLang.Go
```

**方式 B（官网安装包）**：
访问 Go 官方下载页下载 Windows 64 位 `.msi` 安装包（`go1.23.x.windows-amd64.msi` 或更高稳定版），一路 Next 默认安装到 `C:\Program Files\Go\`。

安装完成后，**关闭并重新打开一个 PowerShell 终端**（让系统 `PATH` 生效），执行以下配置与验收命令：

```powershell
# 1. 验证 Go 版本（要求 1.23 或更高，例如 go1.23.x / go1.24.x 等）
go version

# 2. 配置国内高速模块镜像（永久写入 Go 环境配置，无需手动改系统环境变量）
go env -w GOPROXY=https://goproxy.cn,direct
go env -w GO111MODULE=on

# 3. 查看关键路径（确认 GOMODCACHE 和 GOPATH 位置）
go env GOROOT GOPATH GOMODCACHE GOPROXY
```

> **确保 `%GOPATH%\bin` 在系统 `PATH` 中**：运行 `go env GOPATH` 查看路径（通常是 `C:\Users\<你的用户名>\go`）。打开 Windows「编辑系统环境变量」→ 用户变量 `Path`，确认包含 `%USERPROFILE%\go\bin`。否则之后用 `go install` 安装的工具在终端里会提示“无法识别为 cmdlet”。

#### 步骤 2：理解 `go.mod`、`go.sum` 与 `go.work`

先用一个最小命令感受 Go 初始化项目的清爽程度（完全不需要下载任何模板脚手架）：

```powershell
# 在任意工作区外临时目录演示（例如 E:\workspace\go-playground）
New-Item -ItemType Directory -Force -Path "$env:TEMP\go-hello" | Out-Null
Set-Location "$env:TEMP\go-hello"

# 初始化模块：模块名通常形如 example.com/项目名 或 github.com/用户名/项目名
go mod init example.com/hello
```

此时目录里只生成了一个 3 行的 `go.mod` 文件：

```text
module example.com/hello

go 1.23
```

**何时用到 `go.work`（Go Workspace）？**  
在本仓库 `golangExpert` 中，后续会有多个独立的 Go 模块（如 `docs/01-go-internals/labs/lab01-...`、`projects/01-gopulse`、`projects/02-flashflow/v1-monolith`）。如果你用 VS Code 直接打开整个 `golangExpert` 根目录，默认情况下 `gopls` 找不到根目录的 `go.mod` 会弹出警告。  
你有两种干净的处理方式：
- **推荐日常方式**：学哪个实验或项目，就用 VS Code 直接 `File -> Open Folder` 打开对应的具体子目录（如 `projects/01-gopulse`），上下文最干净；
- **多模块联调方式**：需要同时跨多个子模块跳转代码时，在仓库根目录执行 `go work init ./projects/01-gopulse`（后续可用 `go work use <dir>` 追加），生成本地 `go.work` 文件即可让 `gopls` 统一识别（注意：个人临时的 `go.work` 通常不强行提交影响他人）。

#### 步骤 3：配置 VS Code + `gopls` + `Delve` 断点调试

1. 在 VS Code 扩展商店搜索并安装官方插件：**`Go`**（发布者：`Go Team at Google`，插件 ID：`golang.go`）。
2. 按 `Ctrl + Shift + P` 打开命令面板，输入并执行：**`Go: Install/Update Tools`**。
3. 勾选全部工具（核心必选：`gopls`、`dlv`、`staticcheck`、`goplay`），点击确定，等待右下角输出 `All tools successfully installed`。
4. 在 VS Code 用户设置（`settings.json`）中建议开启保存自动格式化与整理导包（类似前端的 Prettier + Auto Import）：

```json
{
  "[go]": {
    "editor.formatOnSave": true,
    "editor.codeActionsOnSave": {
      "source.organizeImports": "explicit"
    }
  },
  "go.toolsManagement.autoUpdate": true,
  "go.lintTool": "golangci-lint"
}
```

5. **验证 Delve 断点调试**：打开任意包含 `main.go` 的模块目录，按 `F5`（或创建 `.vscode/launch.json`）：

```json
{
  "version": "0.2.0",
  "configurations": [
    {
      "name": "Debug Current Package",
      "type": "go",
      "request": "launch",
      "mode": "debug",
      "program": "${fileDirname}"
    }
  ]
}
```

在代码行号左侧点出小红点，按 `F5` 后左侧「变量（Variables）」面板能看到当前栈帧变量且程序停在断点处，即代表 `Delve` 工作正常。

#### 步骤 4：安装 `golangci-lint`（工业级静态代码扫描）

Go 自带的 `go vet` 只检查最确定无疑的严重错误（例如 `Printf` 格式化占位符不匹配、拷贝互斥锁）。工业界项目还会引入 **`golangci-lint`**——它把几十个静态分析器（检查未处理的 `error`、未关闭的 `resp.Body`、死代码、圈复杂度、性能浪费等）打包成一个高速并发扫描器。

在 Windows PowerShell 中安装：

```powershell
# 方式 A（推荐）：通过 winget 安装官方预编译二进制（不依赖本地编译环境，速度最快）
winget install GolangCI.golangci-lint

# 方式 B：如果已安装 Scoop 或 Chocolatey，也可用 choco install golangci-lint
```

> **为什么不推荐用 `go install github.com/golangci/golangci-lint/...`？**  
> 官方文档明确提醒：直接源码 `go install` 容易因依赖版本差异导致误报或构建极慢，始终优先使用官方二进制包管理器（`winget`）或 GitHub Releases 压缩包。

重新打开终端验证：

```powershell
golangci-lint --version
```

#### 步骤 5：配置 Docker Desktop（32GB 宿主机最佳实践）

本课程 Stage 0 和 Stage 1（含项目一 `GoPulse`）只用纯 Go 标准库，不需要启动 Docker；但从 Stage 2 开始，我们会在本机一键拉起 PostgreSQL 16（含 `pgvector`）、Redis 7、Redpanda（Kafka）、Prometheus、Grafana 和 Jaeger。提前配好内存边界能避免后续折腾。

根据 [03-infra-and-docker-design.md](../design/03-infra-and-docker-design.md) 的内存预算：全套基础设施容器 `mem_limit` 总上限约 `5.3 GB`，压测峰值约 `2.3 GB`。在你的 **32GB 宿主机**上，建议给 WSL2 分配 **`10GB`（处于 `8GB`~`12GB` 推荐区间）**。

1. 安装 **Docker Desktop for Windows**，安装时保持勾选 **Use WSL 2 instead of Hyper-V**。
2. 在 PowerShell 中创建或编辑 `%USERPROFILE%\.wslconfig` 文件（控制 WSL2 虚拟机的硬件上限）：

```ini
[wsl2]
# 32GB 宿主机推荐分配 10GB（8GB~12GB 区间），既能轻松跑满全部中间件，又给 IDE/浏览器留足 20GB+ 内存
memory=10GB
# 限制虚拟 CPU 核心数，避免容器压测把宿主机桌面卡顿（可根据你本机逻辑核数调整为一半，如 6 或 8）
processors=6
swap=2GB
```

3. 使 `.wslconfig` 生效（先退出 Docker Desktop，再重启 WSL2，最后重新启动 Docker Desktop）：

```powershell
wsl --shutdown
```

4. 重新打开 Docker Desktop，待左下角显示绿色 **Engine running** 后，在 PowerShell 验收：

```powershell
docker info --format "Server: {{.ServerVersion}} | CPUs: {{.NCPU}} | Memory: {{.MemTotal}}"
docker compose version
```

你应该能看到 `Memory` 接近 `10737418240`（约 10GB），且 `docker compose version` 为 `v2.x+`。

> **提前检查端口占用**：本课程已全局规划所有端口（详见 [03-infra-and-docker-design.md](../design/03-infra-and-docker-design.md)）：`5432`（PG）、`6379`（Redis）、`19092/8085`（Redpanda）、`3000/9090/16686`（可观测性）、`6060`（pprof）、`8080-8084/9091`（Go 服务）。如果本机之前裸装过本地 PostgreSQL 或 Redis 服务，建议在进入 Stage 2 前停用它们的 Windows 开机自启，防止端口冲突。

#### 步骤 6（Windows 必看加餐）：为 `go test -race` 准备轻量 GCC（CGO）

从 Stage 1B 开始，我们会频繁使用 Go 极其强大的**数据竞态检测器（Race Detector）**：`go test -race ./...`，它能在测试运行时精准揪出多核并发下的内存踩踏 Bug。

但有一个很多教程不提、导致 Windows 新手卡半天的真相：**`-race` 参数底层依赖 CGO（Go 调用 C 语言代码与运行时的桥接机制）**。在 Windows 上直接运行 `go test -race ./...`，常见会遇到以下两类提示之一：
- `go: -race requires cgo; enable cgo by setting CGO_ENABLED=1`（尚未开启 CGO 开关）；
- `cgo: C compiler "gcc" not found: exec: "gcc": executable file not found in %PATH%`（本机尚未安装 GCC 编译器）。

提前验证或安装：

```powershell
# 1. 先检查是否已有 gcc
gcc --version

# 2. 若提示找不到 gcc，可通过 winget 一键安装 WinLibs (MinGW-w64 GCC)
winget install BrechtSanders.WinLibs.POSIX.UCRT
```

安装完成后重开 PowerShell，确认 `gcc --version` 输出版本号，然后按需开启 CGO：

```powershell
# 临时在当前终端开启并验证（推荐：平时无需常开，跑 -race 时打开）
$env:CGO_ENABLED="1"
go test -race -v ./...

# 或者永久开启（仅在已确认 gcc --version 正常后执行）
go env -w CGO_ENABLED=1
```

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：照搬远古教程把代码放进 `GOPATH/src` 或关闭 Go Modules
- **❌ 错误写法**：
  ```powershell
  # 2018 年以前的过时教程操作，会导致依赖版本全部失控
  go env -w GO111MODULE=off
  ```
- **✅ 正确写法**：
  ```powershell
  # 始终开启 Go Modules，代码放在任意项目目录，每个项目独立管理 go.mod
  go env -w GO111MODULE=on
  ```

### 坑 2：在 Windows PowerShell 5.1 中照抄 Linux/Mac 终端命令
- **❌ 错误写法**：
  ```powershell
  # PowerShell 5.1 不识别 &&，且不识别前缀环境变量赋值，curl 会调用到 Invoke-WebRequest
  APP_ENV=dev go run . && curl -X POST http://localhost:8080/ping
  ```
- **✅ 正确写法**：
  ```powershell
  # 拆分命令，使用 PowerShell 原生 $env: 语法和 curl.exe
  $env:APP_ENV="dev"
  go run .
  # 另一个终端中测试：
  curl.exe -X POST http://localhost:8080/ping
  ```

### 坑 3：把 `go.sum` 放进 `.gitignore`，或误删 `go.sum`
- **❌ 错误写法**：以为 `go.sum` 只是缓存文件，加进 `.gitignore` 不提交到 Git。
- **✅ 正确写法**：`go.sum` 是供应链安全校验文件（记录每个依赖模块的 SHA-256 哈希），类比 `package-lock.json` / `pnpm-lock.yaml`，**必须和 `go.mod` 一起提交到版本控制**；整理冗余依赖使用官方命令 `go mod tidy`，绝不要手改 `go.sum`。

### 坑 4：Docker Desktop 不配 `.wslconfig` 上限导致内存泄漏体感
- **❌ 错误写法**：装完 Docker Desktop 直接用默认设置，在 32GB 机器上长时间运行容器并反复构建镜像，Linux 页面缓存不断膨胀导致任务管理器里 `VmmemWSL` 飙升到 16GB+。
- **✅ 正确写法**：按 3.3 节配置 `%USERPROFILE%\.wslconfig` 中的 `memory=10GB` 并执行 `wsl --shutdown` 重启生效，从物理上框死容器虚拟机上限。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：工具链与基础设施的工程权衡

| 决策点 | 方案 A | 方案 B | 我们的选择与架构理由 |
| :--- | :--- | :--- | :--- |
| **静态检查组合** | 只用内置 `go vet` | `go vet` + `golangci-lint` | **开发期两者配合**：`go vet` 零延迟适合每次保存和快速验证；`golangci-lint` 适合提交前 / CI 门禁，能抓出未关 Body、未查 error 等高发线上事故隐患 |
| **本地中间件部署** | Windows 本机裸装 PostgreSQL / Redis / Kafka | Docker Desktop + 分层 Compose Profile | **全部容器化**：彻底杜绝“在我电脑上能跑”的环境漂移，一键 `down -v` 随时还原干净实验现场，且 Windows 裸装 Kafka 运维成本极高 |
| **多项目目录组织** | 整个仓库共用 1 个大 `go.mod` | 每个实战项目/实验各自独立 `go.mod` | **独立 `go.mod`**：避免项目一（纯标准库 `GoPulse`）被项目三的 GORM、OpenTelemetry 依赖污染，也更贴合真实团队的独立服务边界 |

### 5.2 AI 生成代码审查哨兵

> 如果你让 AI 帮你生成 Go 环境搭建脚本、`Dockerfile` 或配置说明，它最常犯的 3 个隐蔽错误是：
> 1. **混用过时的 `go get` 安装二进制**：Go 1.17+ 之后，全局安装 CLI 工具必须用 `go install <pkg>@latest`，`go get` 仅用于修改当前项目的 `go.mod` 依赖。看到 AI 让你执行 `go get -u github.com/...` 装工具，直接打回。
> 2. **生成低版本 `go.mod`**：AI 语料里大量残留 `go 1.18` 或 `go 1.20`，这会导致 Go 1.22+ 的新路由语法（`GET /items/{id}`）、循环变量修复语义、`log/slog` 无法生效。审查 `go.mod` 第一眼盯住 `go 1.23` 及以上版本声明。
> 3. **把 Linux Shell 语法塞进 Windows 命令**：看到 AI 给 Windows 用户写 `export CGO_ENABLED=0`、`rm -rf` 或不带 `.exe` 的 `curl -H ...`，必须转换为 PowerShell 原生命令或跨平台 Go 命令。

---

## 6. 动手实验（Hands-on）：零基础跑通第一个 Go 模块、测试与断点调试

- **实验目标**：不借助任何外部搜索，在本地从零创建一个最小 Go 模块，完整走通“初始化 → 编写源码与单元测试 → 静态检查 → 运行测试 → VS Code 断点调试 → 环境体检”闭环。
- **操作步骤**：

1. 在 PowerShell 中创建临时练习目录并初始化模块：

```powershell
New-Item -ItemType Directory -Force -Path "$env:TEMP\go-stage0-check" | Out-Null
Set-Location "$env:TEMP\go-stage0-check"
go mod init example.com/stage0check
```

2. 创建 `main.go`（内容如下，展示 Go 1.23+ 标准库 `fmt` 与 `runtime`）：

```go
package main

import (
	"fmt"
	"runtime"
)

// FormatWelcome 根据姓名生成欢迎语；如果姓名为空，则返回默认称呼。
// 之所以单独拆成纯函数，是为了让 main_test.go 可以直接对其做单元测试。
func FormatWelcome(name string) string {
	if name == "" {
		name = "Go Architect"
	}
	return fmt.Sprintf("Hello, %s! Running on %s (%s/%s)", name, runtime.Version(), runtime.GOOS, runtime.GOARCH)
}

func main() {
	msg := FormatWelcome("Frontend Engineer")
	fmt.Println(msg)
}
```

3. 创建单元测试文件 `main_test.go`（Go 约定：测试文件必须以 `_test.go` 结尾，测试函数必须以 `Test` 开头）：

```go
package main

import (
	"strings"
	"testing"
)

func TestFormatWelcome(t *testing.T) {
	got := FormatWelcome("Alice")
	if !strings.Contains(got, "Hello, Alice!") {
		t.Fatalf("期望输出包含 Hello, Alice!，实际得到: %q", got)
	}

	fallback := FormatWelcome("")
	if !strings.Contains(fallback, "Hello, Go Architect!") {
		t.Fatalf("空姓名时应回退到默认称呼，实际得到: %q", fallback)
	}
}
```

4. 在 PowerShell 中依次执行工程验证四件套：

```powershell
# 1. 运行程序
go run .

# 2. 静态检查（无任何输出且退出码为 0 表示通过）
go vet ./...

# 3. 运行单元测试（-v 打印每个测试用例详情）
go test -v ./...

# 4. 如果已安装 GCC，顺手验证竞态检测器可用（未装 GCC 时跳过或先装 WinLibs）
go test -race -v ./...
```

5. 用 VS Code 打开 `$env:TEMP\go-stage0-check` 文件夹，在 `main.go` 的 `fmt.Println(msg)` 这一行打上红色断点，按 `F5` 启动调试，确认鼠标悬停在 `msg` 上能看到完整字符串。

6. 清理临时目录（可选）：

```powershell
Set-Location $env:USERPROFILE
Remove-Item -Recurse -Force "$env:TEMP\go-stage0-check"
```

- **预期输出 / 验收标准**：
  - `go run .` 输出类似：`Hello, Frontend Engineer! Running on go1.23.x (windows/amd64)`（版本号取决于你安装的 Go 版本，≥ 1.23 即可）。
  - `go vet ./...` 零报错。
  - `go test -v ./...` 输出 `--- PASS: TestFormatWelcome (0.00s)` 与 `PASS`。
  - `golangci-lint --version` 和 `docker info` 均正常输出，且 Docker 内存上限为 `8GB`~`12GB`。

---

## 7. 思考题与自测（Check Your Understanding）

1. **原理对比题**：Node.js 里每个项目都有自己的 `node_modules`，Python 里每个项目都有 `.venv`，为什么 Go 可以让全电脑几十个项目共享同一个 `GOMODCACHE` 而不会发生依赖版本冲突？
2. **网络配置题**：我们在配置代理时写了 `go env -w GOPROXY=https://goproxy.cn,direct`。请解释末尾的 `,direct` 起什么作用？如果公司内部有私有 GitLab 仓库，仅配置 `GOPROXY` 够不够？
3. **架构权衡题**：明明 Windows 本机可以直接下载安装 PostgreSQL 和 Redis 的 `.exe` 安装包，为什么资深后端工程师在 32GB 内存机器上依然坚持用 Docker Compose + Profile 来管理所有本地中间件？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **为什么 `GOMODCACHE` 不会冲突？**  
   因为 `GOMODCACHE` 目录是**严格按「模块路径 + 精确语义化版本号」分层存放且只读的**（例如 `pkg/mod/github.com/gin-gonic/gin@v1.10.0` 和 `...@v1.9.1` 共存于不同目录）。编译项目 A 时，Go 编译器读取 A 的 `go.mod` 精确指向 `v1.10.0`；编译项目 B 时指向 `v1.9.1`。这与 `pnpm` 的全局内容寻址存储（Content-Addressable Store）思路异曲同工，既节省磁盘又彻底隔离版本。
2. **`,direct` 的作用与私有仓库边界**：  
   `GOPROXY` 支持用逗号分隔多个回退源。请求一个包时先问 `goproxy.cn`，如果对方返回 404/410（例如你引用了公司内网的私有仓库），`,direct` 指示 Go 直接连接源仓库（Git 地址）拉取。但在真实企业开发中，私有仓库地址不应该发到公网代理去查（防止暴露内部模块名），还需要额外配置 `go env -w GOPRIVATE=git.mycompany.com/*`，让匹配的域名跳过代理和公网校验数据库（`GOSUMDB`）。
3. **为什么坚持容器化中间件？**  
   核心是**环境一致性、可复现性与零污染清理**。第一，像 `pgvector` 扩展、Redpanda（Kafka 协议）、OpenTelemetry Collector 等组件在 Windows 原生环境几乎没有官方维护或编译极其痛苦；第二，团队协作和自学排障经常需要“把数据库弄脏/压爆后 3 秒还原到初始状态”，容器只需执行 `docker compose down -v; docker compose up -d` 即可重建，而本机裸装卸不干净、端口互抢、配置漂移会浪费大量排查时间。

</details>

---

> **下一篇阅读**：环境验收全部通过后，请进入 [02 — TS / Python 工程师 Go 心智速通与实战改写指南](./02-ts-python-to-go-bridge.md)。
