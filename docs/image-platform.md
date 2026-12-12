# Image 平台

Image 是独立的生图平台，账号仅支持 API Key。客户端默认使用 OpenAI Images API，账号的上游协议由凭证选择；上游协议为 `gemini` 的分组也接受谷歌原生 Gemini 协议（见下文「谷歌原生协议」）：

| 凭证字段 | 说明 |
| --- | --- |
| `image_protocol` | `openai`（默认）、`gemini`、`grok`，忽略大小写及两侧空白 |
| `api_key` | 必填 |
| `base_url` | 可选；分别默认为 `https://api.openai.com`、`https://generativelanguage.googleapis.com`、`https://api.x.ai` |
| `model_mapping` | 沿用账号模型映射；键是客户端模型名，值是上游模型名 |

无需数据库迁移；协议存于现有 credentials JSON。地址格式在账号保存时校验，出站请求仍受部署的上游 URL 策略约束。

## 接口

- `POST /v1/images/generations`
- `POST /v1/images/edits`（JSON `images[].image_url` 或 multipart `image`/`image[]`）
- 上述路径追加 `/async` 可提交异步任务，使用 `GET /v1/images/tasks/:task_id` 查询；需要启用现有图片任务对象存储。
- 同时支持不带 `/v1` 的根路径别名。批量 Images API 暂不支持 Image 分组。

OpenAI 协议复用 API Key Images 转发；Gemini 中 `imagen-` 开头的映射模型走 `:predict`，其他走 `:generateContent`；Grok 走 xAI Images API。创作页对 Image 平台使用 `protocol=openai` 请求格式，模型来自账号映射或协议默认目录。组合分组可显式将 Images 路由指向 `image`；异步提交和创作页当前要求具体的 Image 分组。

## 谷歌原生协议

Image 分组同时接受谷歌原生协议，客户端可直接用 Google SDK 或原生 HTTP 请求：

- `POST /v1beta/models/{model}:generateContent`
- `POST /v1beta/models/{model}:streamGenerateContent`（`alt=sse` 时返回单个 SSE 事件，否则返回只含一个元素的 JSON 数组；上游仍按一次性出图调用，不是真流式）
- `POST /v1beta/models/{model}:predict`（仅 Imagen 模型，`generateContent` 调 Imagen 或 `predict` 调 Gemini 图片模型返回 400）
- `GET /v1beta/models`、`GET /v1beta/models/{model}`：列出分组内 Gemini 协议图片账号可服务的模型及方法，受分组模型白名单过滤

调度只考虑该分组中上游协议为 `gemini` 的 Image 账号；分组只有其他协议账号时返回 Google 格式错误。鉴权沿用 `/v1beta` 的 `x-goog-api-key`（或 `key` 查询参数）。

请求体原样转发，只以 URL 作为模型名的唯一来源（请求体里的 `model` 字段会被忽略）；camelCase 与 snake_case 写法都接受，但同一字段两种写法同时出现返回 400。字段消费在转发前完成，因此嵌套配置重复出现时，计费读取的是实际转发的那一份。以下字段会被拒绝：

- `cachedContent`：缓存资源绑定上游账号，不能跨账号使用
- 任意 `contents` / `systemInstruction` part 中的 `fileData`：Files API 资源只属于一个上游 key，换号会失败并可能误判账号异常；参考图请用 `inlineData`

计费：按上游实际返回的最终图片数（不含思考中间图）× `generationConfig.imageConfig.imageSize`（Imagen 为 `parameters.sampleImageSize`）档位；未写按 1K，写了模型不支持的档位返回 400。Imagen 的 `parameters.sampleCount` 不写时按 4 张预估预留，实际按返回张数计费。除按张计费外，还按模型输入 token 价（含缓存读取）乘分组 token 倍率计费；上游没返回图片（含安全拦截、只有文字）时返回错误且不计费。上游 400 仅当 Google 返回结构化 `API_KEY_INVALID` 才视为账号问题，`INVALID_ARGUMENT` 文案里的客户端字段名不会导致账号冷却。

`streamGenerateContent` 与非流式请求共用同一条转发、余额预留、换号和用量记录路径；单次只调一次上游，`candidateCount` 大于 1 时按响应实际返回的张数计费。

## 同步上游模型

管理端创建或编辑 Image 账号时，可以使用“从上游同步模型”获取真实模型列表。已保存账号调用 `POST /api/v1/admin/accounts/:id/models/sync-upstream`；创建预览调用 `POST /api/v1/admin/accounts/models/sync-upstream-preview`，请求体沿用 `platform`、`type`、`base_url`、`api_key`、`model_mapping`，新增可选 `image_protocol`，为空按 openai 处理。响应仍为 `models`、可选 `metadata` 和 `warnings`；同步只查询模型目录，不调用生图接口，也不会自动修改模型映射。

- openai：Bearer 鉴权请求 `/v1/models`，保留名称含 `image` 或以 `dall-e-` 开头的模型（包括 `gpt-image-*`、`chatgpt-image*`）。
- gemini：`x-goog-api-key` 鉴权请求 `/v1beta/models`，最多读取 20 页；去掉 `models/` 前缀，保留 `imagen-*` 和名称含 `image` 的模型。
- grok：Bearer 鉴权优先请求 `/v1/image-generation-models`，保留其中全部模型；仅在该接口返回 404/405 时回退 `/v1/models`，再保留名称含 `image` 或 `imagine` 的模型。

地址取自账号协议对应的默认地址或 `base_url`，沿用现有同步功能的上游地址校验、代理和响应大小限制。过滤后没有识别出图片模型但原列表非空时，返回完整列表并附 `image_models_not_identified` 警告，管理员需手动挑选；上游本身返回空列表则报错。Image 同步跳过 Codex 能力元数据补全，避免自定义图片模型因缺少文本上下文信息而同步失败；上游错误不向前端返回凭证或原始响应体。

## 参数与限制

Gemini/Imagen 默认返回 `b64_json`，显式 `response_format=url` 返回 400。转换协议 Grok 默认也请求 `b64_json`，上游仅返回 URL 时会安全下载并回填，下载失败则返回错误且不计费；请求 `url` 但上游只给 base64 时，转换为 `url: "data:<mime>;base64,<data>"`，按实际图片数计费，无法识别 MIME 时使用 `image/png`。OpenAI 透传协议不改变上游默认格式，建议显式传 `response_format`。Gemini generateContent 的 `n` 为 1–4，最多 4 路并发调用，结果顺序和调用顺序一致；部分失败不会取消其他调用。Imagen 为 1–4，Grok 为 1–10。Imagen 不支持 edits；Gemini 支持内联参考图，Grok 支持 URL 或 data URL。Image URL 下载在连接时解析、验证并固定公网 IP，逐跳校验重定向，每图最大 20 MiB；账号配置代理时拒绝需要本地下载的参考图或回填，避免代理出口绕过校验。

转换协议对不支持的字段或组合返回 400 `invalid_request_error`，例如 stream、mask、非默认 background/style 等。size 必须精确匹配上游比例，不会选择近似比例。Gemini 2.5 Flash Image 仅 1K，Gemini 3 Pro 支持 1K/2K/4K，Imagen 4 标准/ultra 支持 1K/2K，Grok 支持 1K/2K。`WxH` 超过模型最高档位时保留比例并降到最高支持档，例如 Gemini 2.5 收到 `1536x1024` 按 3:2 出 1K；显式 `2K`/`4K` 超出能力时仍返回 400。创作页展示能降档的尺寸，并按实际档位估价。

## 计费与错误

按成功响应实际返回的图片数乘以现有按张单价；部分成功只收取实际出图数，零张、失败及安全拦截不收费。上游 token 用量可记入日志，但不改变 Image 平台按张计费口径；日志保留账号平台、图片数量、实际尺寸档位和客户端输入尺寸。转换器选定的档位优先用于结算；账号未选定前，预占和创作估价按可选账号的实际档位取最高费用。余额和平台额度预检沿用现有 Images 链路。

仅转换器标记 `Retryable` 的错误允许切换账号，包括 429、5xx，以及账号鉴权/额度故障。普通参数错误及内容安全拦截不重试。重试耗尽保留最后一次转换后的状态、type、code、param，429 传递经过安全校验的 Retry-After。首条 SSE 错误尚未出图时也适用换号；已出图后发送脱敏终止事件，按成功图数计费。

错误消息及账号状态会按所有非空真实 API Key、上游地址和主机名脱敏；少于 6 字符的 Key 使用固定错误消息，避免在正常文字中替换造成误读。客户端与日志不包含原始堆栈；异步失败保留同步错误的 type/code/param。明确的 401/无效 Key 停用账号，普通 403、额度及地区问题使用 5 分钟冷却；参数错误和安全拦截不改变账号状态。一次多调用请求至多触发一次副作用，优先级为凭证、额度、限流、服务故障。本地校验 400 不计入账号调度失败。

## 测试连接

管理端单个 Image 账号支持“测试连接”，沿用 `POST /api/v1/admin/accounts/:id/test` 与现有 SSE 事件结构。测试会用该账号真实生成 1 张 1K 图片（`n=1`、`size=1024x1024` 或协议等价值、`response_format=b64_json`），产生上游费用；不会写入用户 usage、扣减余额或创建用户账单。模型使用请求的 `model_id`，省略时取模型映射中的第一个可用模型或协议默认模型；不可用模型会明确报错。`prompt` 省略时使用默认图片提示词。

Image 账号的 `GET /api/v1/admin/accounts/:id/models` 模型对象额外包含布尔字段 `supports_reference_image`，按映射后的实际上游模型和协议计算：Gemini 的 Imagen predict 模型为 false，Gemini generateContent、Grok、OpenAI 为 true。公开别名不决定能力。目录与连接测试共用模型列表顺序，省略 `model_id` 时选择目录第一项；有具体映射时列出具体映射键，只有通配符映射时列出能匹配账号范围的协议默认具体模型。其他平台的模型对象不增加该字段。

可通过 `image_data_url` 提供参考图：OpenAI、Grok 和 Gemini generateContent 走编辑，Imagen 带参考图则在发上游前明确拒绝。测试复用 Images 转发核心，通过 `test_start`、`status`、`content`、`image`、`test_complete` 事件展示结果，失败输出 `error`；凭证和上游地址继续按 Image 错误规则脱敏。Image 测试失败不额外停用或冷却账号；这与旧 OpenAI/Gemini 图片测试一致，旧 Grok 图片测试仍保留自身的临时冷却行为。成功后由现有测试 handler 按需恢复账号错误和限流状态，不改变手工暂停调度的开关。

文本测试题、批量题目测试、定时题目测试不适用于 Image 账号，后端会明确拒绝；前端批量题测会跳过 Image。旧定时连接测试计划可配置 Image 账号，每次执行同样真实出图并产生上游费用，成功时按 `auto_recover` 恢复错误/限流状态；它没有题目测试的失败自动暂停/通过自动打开机制。定时连接测试结果仅保存文本摘要，不保存生成的图片字节。
