# 光序校园助手后端

面向西安建筑科技大学，支持考试、课表、成绩、绩点、培养方案、空教室、校车、校园地图和校园百科。服务按请求处理对话和教务数据。

## 本地联调

在本目录用 Air 启动热重载。首次运行时，Go 会下载 Makefile 指定的 Air 版本。Air 启动时会读取可选的 `.env`，修改环境变量后重启 Air。

~~~sh
make dev
~~~

也可以用 `make run` 或 `go run .` 直接启动。`make build` 将可执行文件写入 `bin/xauat_data_ai`。`make test`、`make test-race` 和 `make vet` 分别运行测试、竞态检测和静态检查。`make clean` 清理本地二进制和 Air 产物。

服务默认在 `127.0.0.1:8080` 运行样例模式，无需密钥。以下命令分别查询样例考试和校园卡补办资料。

~~~sh
curl -fsS http://127.0.0.1:8080/healthz

curl -sSN http://127.0.0.1:8080/v1/chat \
  -H 'Content-Type: application/json' \
  -H 'Authorization: Bearer sample-session' \
  -d '{"message":"我下一场考试是什么时候"}'

curl -sSN http://127.0.0.1:8080/v1/chat \
  -H 'Content-Type: application/json' \
  -d '{"message":"校园卡丢了怎么补办"}'

curl -sSN http://127.0.0.1:8080/v1/chat \
  -H 'Content-Type: application/json' \
  -d '{"message":"需要去哪里呢","context":{"wikiTopic":"校园卡"}}'
~~~

把样例考试的会话改为 `sample-expired`、`sample-empty` 或 `sample-error`，可分别试跑失效会话、无待考和上游失败。询问「校园停车怎么办理」可以试跑百科无结果。样例百科的链接可打开本地样例文章，办理内容均为合成数据。样例考试日期随北京时间变化。

## 内网联调接口

`POST /v1/chat` 接收 UTF-8 JSON。`message` 必填，最多 1,000 个字符。`context.wikiTopic` 可选，最多 64 个字符，来源为前一条回复的 `done.wikiTopic`，只用于补全百科追问。请求体上限 8 KiB。公开百科请求省略教务会话头。

校验通过后返回 HTTP 200 和 `text/event-stream`。每个事件的数据行都是一个 JSON 对象，按表格中的顺序发送。

| 事件 | 字段 |
| --- | --- |
| `text` | `text` 是完整的回复。 |
| `component` | 可选。包含 `version`、`type`、`data`。 |
| `done` | `code` 表示任务结果，`wikiTopic` 随适用的百科回复返回。 |

联调组件 `version` 为 `1`。`exam_card` 的 `data` 包含 `name`、`time`、`location`。`wiki_source_card` 的 `data` 包含 `title`、`summary`、`url`。Flutter 遇到未知版本或组件时可以直接展示同一回复的 `text`。客户端负责本地 A2UI 映射。

以下七类卡片也使用版本 1。每张卡片的 `data` 包含 `heading` 和 `rows`，每行有 `title` 和 `detail`。卡片最多预览 10 条，截断时标出总量。App 使用本地固定路由打开完整功能。查询结果由 Go 直接组装，不传给模型。

| 联调提问 | 组件 | EduApi GET 路由 |
| --- | --- | --- |
| 今天课表 | schedule_card | /v1/assistant/data/courses |
| 我的成绩 | scores_card | /v1/assistant/data/scores |
| 累计绩点 | gpa_card | /v1/assistant/data/scores |
| 培养方案 | program_card | /v1/assistant/data/program |
| 草堂今天第1-2节有哪些空教室 | classroom_card | /v1/assistant/data/rooms/{campus}/{date}/{first}/{last} |
| 明天校车 | bus_card | /v1/bus/NewData/{date} |
| 校园地图 | campus_map_card | /v1/map |

前五项在样例模式使用 `sample-session`。线上本科用户同意后，App 在带教务登录态的聊天请求中加入 `X-Assistant-Consent: academic-v1`。EduApi 按请求签发一次性授权，只允许读取其中一项或考试。缺此头的旧客户端仍仅允许考试。校车和地图回调不带服务密钥或授权。部署时先更新 EduApi，再更新 Go 和 App。日期按北京时间，空教室需提供校区和节次。绩点按光序 ScoreList 规则估算。

可用 [考试 SSE 样例](examples/next-exam.sse) 和 [百科 SSE 样例](examples/wiki-source.sse) 验证解析器。

| `done.code` | 含义 |
| --- | --- |
| `ok` | 已返回结果。 |
| `login_required` | 进入光序现有教务登录流程。 |
| `no_results` | 没有符合条件的记录。 |
| `clarify` / `invalid_date` | 需要补充校区和节次或更正日期。 |
| `academic_disabled` / `academic_unavailable` | 登录类型未开放或数据暂时不可用。 |
| `no_upcoming_exam` | 教务返回的安排中没有尚未开始的考试。 |
| `exam_unavailable` | 考试数据暂时无法获取、解析或验证。 |
| `exam_disabled` | 个人查询或当前登录类型尚未开启。 |
| `wiki_not_found` | 未找到可回答问题的已发布文章。 |
| `wiki_unavailable` | 百科查询或摘要生成失败。 |
| `unsupported` | 问题超出首版范围。 |
| `model_unavailable` | 意图识别失败或模型返回无效结果。 |
| `timeout` | 本次对话超时。 |

HTTP 校验错误返回 `{"code":"…"}`。400 表示 `invalid_request` 或 `secure_transport_required`，405 表示 `method_not_allowed`，413 表示 `request_too_large`，415 表示 `unsupported_media_type`，429 表示 `busy`。429 包含 `Retry-After`。断流时，客户端可以展示已收到的文字，并根据是否收到 `done` 判断本次回复是否完整。

## 真实上游配置

环境变量由运行环境注入。模型和百科始终使用 HTTPS。同机 EduApi 可显式启用内网 HTTP。模型端点需兼容 OpenAI Chat Completions 的 JSON 对象响应格式。

| 变量 | 默认值或用途 |
| --- | --- |
| `APP_MODE` | `sample` 或 `live`，默认 `sample`。 |
| `LISTEN_ADDR` | `127.0.0.1:8080`。 |
| `CHAT_TIMEOUT` | 上游对话总时限，默认 `20s`。 |
| `CHAT_MAX_CONCURRENT` | 对话并发上限，默认 `16`。 |
| `MODEL_BASE_URL` | 真实模式必填，如 `https://api.openai.com/v1`。服务自动拼接 `/chat/completions`。 |
| `MODEL_API_KEY`、`MODEL_NAME` | 真实模式必填。 |
| `ALLOW_INTERNAL_HTTP` | 代码默认 false。同机部署模板显式设为 true，仅限可信的共享网络。 |
| `CHAT_SERVICE_KEY`、`CALLBACK_SERVICE_KEY` | 两个方向各自独立的服务凭据。 |
| `WIKI_MCP_URL` | `https://baike.xauat.site/api/mcp`。 |
| `WIKI_MCP_TOKEN` | 真实模式必填。 |
| `WIKI_ORIGIN` | 百科原文链接站点，默认 `https://baike.xauat.site`。 |
| `TLS_CERT_FILE`、`TLS_KEY_FILE` | 同机 HTTP 留空。live 的 TLS 模式必须成对配置。 |

### 内部授权与验收

从旧考试协议迁移时，升级前关闭 `ASSISTANT_UNDERGRADUATE` 并等待在途请求结束。从 Go 环境中删除旧考试地址配置，先更新 Go，再更新 EduApi。确认两个容器位于同一个 `xauat-net`，先验收百科，再在隔离环境开启本科查询。旧版与新版考试协议不兼容，回滚时关闭本科查询并成对恢复镜像及对应配置。

`tools.go` 统一登记意图、模型说明、权限与处理函数。百科仅接收脱敏输入，考试要求 `exams:read`。新增个人工具需同时扩展 EduApi 的授权签发、端点权限和字段裁剪。REST 列表必须满足 `code=0` 且 `total` 等于 `data` 数组长度。

同机将两个容器加入同一外部桥接网络 `xauat-net`。Go 配置 `ALLOW_INTERNAL_HTTP=true`，EduApi 配置 `ASSISTANT_ALLOW_INTERNAL_HTTP=true` 和 `ASSISTANT_CHAT_URL=http://xauat-data-ai:8080/v1/chat`。Go 内置 `GET http://xauat-eduapi:8080/v1/exam`，无需配置教务基础地址或逐项接口地址。Docker 别名必须解析到签发 Grant 的同一实例。无需配置证书或 COMPOSE_TLS。两端都不通过系统代理发送内部凭据。

HTTP 不加密服务密钥、一次性授权、问题和教务数据。只允许可信容器加入网络，禁止公网反代 Go。公网网关拒绝带 `X-Assistant-Service` 的请求，保留 App 的普通 `GET /v1/exam`。限制宿主机 EduApi 端口的直接访问。生产客户端 POST /v1/assistant/chat 到 EduApi。EduApi 向 Go 发送 X-Assistant-Service 和 X-Assistant-Access（granted、login_required、exam_disabled 或 exam_unavailable）。只有 granted 附带 Bearer 一次性 Grant。个人查询分支仅发送回调服务凭据和 Bearer Grant，不传 Cookie 或学号。仅 HTTP 401 且业务码为 20001 时提示登录。关闭代理缓冲、请求及响应正文和认证头日志。每个 EduApi 副本配独立 Go 实例，回调禁止经随机负载均衡。

验收题「校园卡丢了怎么补办」，追问「需要去哪里呢」。核对[校园卡](https://baike.xauat.site/zh/wiki/生活/校园卡)第二节，先挂失，可自助补卡或带身份证到后勤卡务中心。无结果题「校园月球基地通行卡怎么补办」。以专用 LuckyWiki 只读凭据联调。考试登录模式只在 EduApi 通过两账号隔离验证后开启。

## Docker 打包

在支持 BuildKit 的 Docker 环境中运行 `make package` 或 `./build.sh`，默认构建 `xauat-data-ai:local`。容器内监听 8080，下面的示例将端口发布到宿主机的回环地址。

~~~sh
make package
docker run --rm -p 127.0.0.1:8080:8080 xauat-data-ai:local
~~~

容器启动后，在另一个终端检查服务。

~~~sh
curl -fsS http://127.0.0.1:8080/healthz
~~~

可用 `IMAGE` 指定镜像名和标签，`PLATFORM` 指定目标平台，`ARCHIVE` 将镜像额外导出为 tar 文件。打包只构建本地镜像和可选归档。

~~~sh
IMAGE=xauat-data-ai:v0.1.0 PLATFORM=linux/amd64 ARCHIVE=dist/xauat-data-ai-linux-amd64.tar ./build.sh
docker load -i dist/xauat-data-ai-linux-amd64.tar
~~~

真实模式通过 `docker run --env-file` 注入配置。启用服务端 TLS 时，将证书和私钥只读挂载到容器，设置容器内的 `TLS_CERT_FILE` 和 `TLS_KEY_FILE`，并确保运行用户 `65532` 可读取它们。

## CI/CD 与服务器部署

[LumarisTeam/xauat_data_ai](https://github.com/LumarisTeam/xauat_data_ai) 沿用 Luminous 的镜像发布流程。PR 到 `main` 时运行 `go vet ./...` 和 `go test ./...`；推送到 `main` 或在 `main` 手动触发 Actions 时，测试通过后构建并推送镜像。GHCR 地址为 `ghcr.io/lumaristeam/xauat_data_ai`（由仓库名自动生成），每次发布包含完整提交 SHA 标签和 `latest`。服务器手动执行拉取部署，不会在 CI 中自动重启。

工作流位于 `.github/workflows/build-image.yml`，使用 `GITHUB_TOKEN` 发布 GHCR，使用 BuildKit/GitHub Actions 缓存。若仓库已有关联的同名 Package，需允许该仓库写入 Package。

在 GitHub 仓库的 Settings → Secrets and variables → Actions 中配置香港 TCR。仓库级 `MIRROR_REGISTRY` 和 `MIRROR_NAMESPACE` 覆盖组织默认值，登录凭据可以继承组织配置。确认香港地域的 `lumaris_hk` 命名空间已创建，凭据具有推送权限。

| 类型 | 名称 | 示例或用途 |
| --- | --- | --- |
| Variable | `MIRROR_REGISTRY` | `hkccr.ccs.tencentyun.com` |
| Variable | `MIRROR_NAMESPACE` | `lumaris_hk` |
| Secret | `MIRROR_USERNAME` | 镜像仓库用户名 |
| Secret | `MIRROR_PASSWORD` | 镜像仓库密码 |

两个 Variable 都设置后启用双推。部署脚本默认从 `hkccr.ccs.tencentyun.com/lumaris_hk/xauat_data_ai:latest` 拉取。若只发布到 GHCR，部署时设置 `USE_GHCR=1`。

服务器需要 Docker、Compose v2、Bash 和 curl。将 `deploy/` 目录复制到服务器，创建配置后部署：

~~~sh
cd deploy
cp .env.example .env
# 编辑 .env；默认 sample 可先验证部署，再配置 live 模式。
./build_from_ghcr.sh
# 生产发布建议指定完整 SHA，回滚也可以传入历史 SHA 或镜像摘要。
./build_from_ghcr.sh hkccr.ccs.tencentyun.com/lumaris_hk/xauat_data_ai:<完整提交SHA>
~~~

私有仓库可先 `docker login hkccr.ccs.tencentyun.com`，使用 GHCR 时执行 `docker login ghcr.io`（GHCR 使用含 `read:packages` 权限的凭据），或传入 `PULL_USERNAME` 和 `PULL_TOKEN`，脚本通过标准输入登录并在退出时登出。需要保留已有 Docker 登录状态时，使用预先登录的方式。

可直接传入完整镜像地址，也可设置默认镜像来源。脚本参数由 shell 环境传入，`deploy/.env` 用于应用配置：

~~~sh
USE_GHCR=1 ./build_from_ghcr.sh
# USE_GHCR=1 强制使用默认 GHCR 地址；显式 IMAGE 或位置参数始终优先。
APP_PORT=18080 ./build_from_ghcr.sh
~~~

部署脚本自动创建或复用 `xauat-net`，若自定义 NETWORK_NAME，两边脚本须使用同一值。直接运行 Compose 时请先建好外部网络。默认发布到宿主机 `127.0.0.1:8082`，供本机 `curl -fsS http://127.0.0.1:8082/healthz` 检查。EduApi 使用网络别名和容器端口，不经过宿主机映射。容器内监听固定为 `:8080`。部署脚本先校验配置、拉取镜像，再更新容器，最多等待 `READY_TIMEOUT` 秒（默认 60）检查 `/healthz`。支持 `sh build_from_ghcr.sh`。同名旧容器由 `docker run` 创建时，确认后使用 `TAKE_OVER=1` 接管；属于其他 Compose project 时需设置 `COMPOSE_PROJECT_NAME` 沿用它。

脚本会为旧镜像保留本地回滚标签并输出回滚命令，因此即使先前使用 `latest` 也能找回原镜像。回滚时沿用发布时的 `APP_PORT`、`COMPOSE_TLS` 等参数；这只回滚镜像，应用配置和证书由服务器单独管理。就绪检查失败时脚本输出日志、返回非零状态，并提供旧镜像回滚命令。

跨主机或不可信网络需切回 TLS。两端内网 HTTP 开关都设为 false，EduApi 的 `ASSISTANT_CHAT_URL` 换成 HTTPS。TLS 模式下 Go 固定访问 `https://xauat-eduapi:8080/v1/exam`，配对端需直接提供 HTTPS，证书须覆盖该主机名且受 Go 容器信任。启用 Go 服务端 TLS 时，把证书放入 `deploy/certs/` 并确保 UID `65532` 可读取，在 `deploy/.env` 中设置以下路径，再叠加 TLS 配置：

~~~dotenv
TLS_CERT_FILE=/run/tls/fullchain.pem
TLS_KEY_FILE=/run/tls/privkey.pem
~~~

~~~sh
COMPOSE_TLS=1 ./build_from_ghcr.sh hkccr.ccs.tencentyun.com/lumaris_hk/xauat_data_ai:<完整提交SHA>
~~~

证书目录只读挂载到 `/run/tls`。脚本自动检测 HTTP/HTTPS；HTTPS 健康探测跳过证书校验，仅用于宿主机到容器的就绪检查。`.env`、证书和私钥不会进入 Git 或镜像构建上下文。原有 `build.sh` / `make package` 继续用于本地源码打包和 tar 导出。

## 验证

~~~sh
go test ./...
go test -race ./...
go vet ./...
~~~
