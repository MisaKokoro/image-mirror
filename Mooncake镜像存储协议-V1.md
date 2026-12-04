# image-mirror 与预热端的 Mooncake 存储协议 V1

本协议适用于 `feat/cpp-sdk-layer-range`。每个原始压缩层按内容摘要存为一个 Mooncake 对象。OverlayBD 请求其中一段数据时，image-mirror 查询对象长度，通过 Mooncake C++ SDK 直接读取指定偏移和长度。所有 key 共用固定前缀 `image-mirror/v1/`。

## 对象与 key

下表省略公共前缀。摘要均保留算法名和冒号，例如 `sha256:<64 位小写十六进制>`。`R` 是完整的源仓和仓库路径，保留显式端口，例如 `127.0.0.1:22886/library/busybox`。

| Key 后缀 | 如何生成 | Value 与保留策略 |
| --- | --- | --- |
| `ref/<R>:<tag>` | 使用客户端拉取的完整镜像名，例如 `ref/docker.io/library/busybox:1.36.1` | 转换后的 manifest 或 image index 的完整 digest，纯文本、无换行。hard pin，允许更新 tag。 |
| `manifest/<M>` | 对转换工具输出的 manifest 或 index 的原始 JSON 字节计算摘要 M | 同一份原始 JSON 字节。hard pin。index 引用的子 manifest 按各自摘要单独写入。 |
| `meta/<D>` | D 取自转换后 manifest 的 `config.digest` 或 `layers[].digest` | 完整 config JSON 或完整 turboOCI 元数据包。每个 digest 一个对象，hard pin。 |
| `blob/<D>/data` | D 取自同一层的 `annotations["containerd.io/snapshot/overlaybd/turbo-oci/target-digest"]` | 原始压缩层从偏移 0 到末尾的字节，长度即 Mooncake value 的字节数。整个对象可驱逐。 |
| `url/<H>`（可选） | H 是对 `scheme://host/escaped-path` 的精确字符串计算的 SHA-256，含 `sha256:` 前缀。计算时省略查询串，保留显式端口和路径转义。 | 原始层 digest 的纯文本。读取端也接受含 `digest` 字段的历史 JSON。仅在该稳定地址唯一标识一个层时登记。 |

同一 digest 的内容可以跨仓库、跨 tag 复用。单层、单平台、单 tag 的镜像通常涉及五个对象：一个 ref、一个 manifest、一个 config、一个 turboOCI 元数据包和一个原始层。config 和元数据包里的文件均保持转换工具输出的字节形式。

## 预热与发布

1. 获取原始镜像并转换为 turboOCI。保留转换后 manifest 的原始字节。使用对外的镜像名生成 ref，临时转换仓库的名字仅用于获取转换产物。
2. 解析 manifest 描述符，校验 config 和各层元数据包的大小及 digest，分别整存到 `meta/<D>`。对每个 target digest 取得原始压缩层，校验摘要，整存到 `blob/<D>/data`。按内容寻址的重复写入应验证已有内容。
3. 写入并校验 manifest；若发布 index，先准备其引用的子 manifest。所有依赖写入成功后，最后更新并验证 `ref/<R>:<tag>`。依赖写入失败时停止发布该 tag。

当前 TCP 内存存储使用 offset 分配器时，单个 segment 需要有足够连续空间容纳整层。在测试机上已验证 1 GiB 原始层整存并按区间读取。`--chunksize` 在整层布局中只控制读取窗口；调节窗口无需改 key 或重新预热。

## Docker 和 OverlayBD 怎样读取

| 请求 | 读取路径与缺失行为 |
| --- | --- |
| Docker `GET/HEAD /v2/<repo>/manifests/<tag>?ns=<registry>` | 从唯一的 `ns` 和仓库路径得到 R，先读 ref，再读 manifest。按 digest 请求时直接读 manifest。对有效请求，映射或 manifest 读取失败返回 `404 MANIFEST_UNKNOWN`，Docker resolver 可尝试源仓。 |
| Docker `GET/HEAD /v2/<repo>/blobs/<D>?ns=<registry>` | config 和 turboOCI 元数据包均读 `meta/<D>`。HEAD 查询对象长度；GET 读取整对象并校验摘要，再按 HTTP 请求返回。缺失返回 `404 BLOB_UNKNOWN`，存储或完整性错误返回 503，由预热端恢复。 |
| OverlayBD `GET/HEAD /accelerator/<完整下载 URL>` | 从标准 Registry blob 路径或已识别的 CDN 路径解析原始层 D。布局缓存未命中时先查询 `blob/<D>/data` 的对象长度 N。HEAD 用 N 生成响应头；GET 用 `get_into_ranges` 从同一 key 读取所需区间。 |

Docker 负责将短名展开，例如 `busybox:1.36.1` 对应 `ns=docker.io`、仓库路径 `library/busybox`。已识别的 HTTPS CDN 路径包括 Kubernetes 的 `cdn.registry.k8s.io/containers/images/<D>` 和 Docker Hub 的 `production.cloudfront.docker.com/registry-v2/docker/registry/v2/blobs/sha256/<前两位>/<64位摘要>/data`。其他下载 URL 可通过可选的 `url/<H>` 找到 D；映射缺失时直接转发本次 GET/HEAD 和 Range。

**读取示例。** 测试套件 ARM64 BusyBox 的 `fixture/turbo-busybox/manifest.json` 的摘要为 `sha256:95731a5945f93828b7bacb622170a708ddebda66b2bec014e80fd80d20115126`。`layers[0].digest` 指向 92,513 字节的元数据包，其 `target-digest` 则指向 1,896,265 字节的原始压缩层。以下请求以测试 registry 为下载地址。

```http
GET /accelerator/http://127.0.0.1:22886/v2/library/busybox/blobs/sha256:821d9dafb26dc8e4afce2273366520f49e38f8f679a72fc512f2a83e62f442b7 HTTP/1.1
Range: bytes=4096-8191
```

命中时，镜像站从 `image-mirror/v1/blob/sha256:821d9dafb26dc8e4afce2273366520f49e38f8f679a72fc512f2a83e62f442b7/data` 读取 offset 4096、length 4096（假设窗口至少 4096 字节），返回以下响应头及这 4096 字节。

```http
HTTP/1.1 206 Partial Content
Content-Range: bytes 4096-8191/1896265
Content-Length: 4096
```

超过窗口的请求按升序从同一对象读取多个区间。镜像站可按 D 缓存成功取得的层长和布局。数字总长同样用于 TCMU 首字节探测、后缀 Range 和越界判断。请求起点越界时返回 416 和 `Content-Range: bytes */N`。

## 驱逐、回源与旧数据

- **驱逐后的读取。** 即使层长度已缓存，读取窗口时仍可能遇到对象已驱逐。此时镜像站从本次请求的 `/accelerator/` 后取得完整 URL，按所需区间回源，保留原始查询串和签名，可跟随重定向。补读的数据仅用于本次响应。若新旧布局均缺失，则从该 URL 获取总长（标准 registry 用 HEAD，签名下载地址用首字节 Range），再读取请求区间。存储超时、损坏等错误按异常处理。
- **兼容已有分块。** 布局查询时仅在 `blob/<D>/data` 缺失后读取历史 `blob/<D>/info`。其中 `{"size":N}` 给出非负总字节数。旧数据块 key 为 `blob/<D>/chunks/<B>/<i>`，B 是旧预热块大小，i 是从 0 开始的块号，均为十进制。偏移 p 对应块号 `p / B`（整数除法）。代理按旧块大小读取完整块并截取所需区间，缺块按请求 URL 补读。读取旧布局时 `--chunksize` 必须与 B 一致。
- **滚动升级。** 先部署支持整层读取的镜像站，再将预热端切到整层写入。新预热只为原始层写 `data`，省去 `info`、各个 chunk 和源站地址记录。旧布局已被进程缓存时，缓存项淘汰或进程重启后才会重新选择布局。旧代理退出后可按部署计划回收历史分块。

预热实现见 [seed.py](tests/e2e/seed.py) 和 [seed_store.py](tests/e2e/seed_store.py)。布局选择与区间读取见 [blob_info.go](internal/catalog/blob_info.go) 和 [blob.go](internal/catalog/blob.go)。
