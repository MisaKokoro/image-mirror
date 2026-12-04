# image-mirror

面向沙箱内 containerd 和 OverlayBD 的只读 turboOCIv1 镜像站。进程使用 Mooncake C SDK 的 TCP 客户端读取对象。部署在可信沙箱网络中，入口共享同一个预热命名空间，当前没有按调用者或仓库鉴权。

## 代码结构

根目录的 `main.go` 组装存储、回源客户端和 HTTP 服务，也是现有构建命令的入口。

| 包 | 职责 |
| --- | --- |
| `internal/registryhttp` | 解析 Registry V2 和 OverlayBD 请求、处理 HTTP Range 与响应状态，管理已开始的响应流。 |
| `internal/catalog` | 维护预热 key 和元数据格式，解析 tag、校验 manifest，按需拼接缓存和源站字节。 |
| `internal/objectstore` | 定义只读对象接口和原始层块大小上限。缺失对象通过 `fs.ErrNotExist` 表示。 |
| `internal/objectstore/mooncake` | 管理原生 SDK、注册缓冲区及其生命周期，实现对象读取。 |
| `internal/upstream` | 打开源仓 blob，处理 registry 鉴权与 Range 响应校验。 |

接入另一种对象存储时实现 `objectstore.Reader`，并在启动入口注入。扩展回源方式时实现 `catalog.OpenOrigin` 和 `catalog.RangeReader`。协议测试通过 HTTP 入口运行，分块读取可在 `catalog` 中独立验证。

## 预热端存储约定

所有 key 共用固定的布局版本 `image-mirror/v1/`。代理和预热端自动生成下列后缀。升级前使用其他存储前缀的部署需要把对象迁移到该路径或重新预热。

| Key | Value |
| --- | --- |
| `ref/docker.io/library/ubuntu:latest` | 转换后的 manifest 或 image index 的 digest，纯文本，无换行 |
| `manifest/<digest>` | manifest 或 index 的原始 JSON 字节，摘要必须与 key 相符 |
| `meta/<digest>` | config 或单个 turboOCI 压缩元数据包的完整原始字节 |
| `blob/<digest>/info` | 原始压缩层总长，例如 `{"size":264141}` |
| `blob/<digest>/chunks/<B>/<i>` | 原始压缩层的第 i 块，B 是十进制字节数。块号从 0 开始，尾块保留实际长度 |
| `url/<sha256-digest>` | 可选重定向映射。摘要输入为 `scheme://host/escaped-path`，value 为 digest，兼容带 digest 的历史 JSON 对象 |

预热端校验 manifest、config、元数据包和目标层的摘要，用 hard pin 保留 ref、manifest、meta 和 info，最后通过 upsert 发布 tag。索引及其子 manifest 分别存储。原始层按 `--chunksize` 切块，不同块大小的布局共享 info。元数据支持单对象超过 16 MiB，容量取决于集群分配器和 segment 的连续可用空间。Go 读取端按大对象长度临时注册接收缓冲区，config 和 turboOCI 元数据的 GET 可并发读取和返回，每个响应写出期间持有对应的对象数据。HEAD 仅读取对象长度。

同为 V1 的旧部署先预热新布局，再切换代理。迁移已存在的对象时确认 pin 状态，旧 info 的 `chunkSize` 和 `origin` 字段会被忽略。重定向记录原先只存 digest 或 digest 加 repository 的，仍能读取已缓存的块；回源时只使用本次请求携带的 URL。旧块及 origin key 的回收由部署单独安排。

Docker 客户端负责展开短名。在配置了 hosts.toml 的 Docker 28.5.2 上，`docker pull ubuntu:latest` 和 `docker pull docker.io/library/ubuntu:latest` 都向代理发出 `HEAD /v2/library/ubuntu/manifests/latest?ns=docker.io`。代理从 `ns` 读取源仓域名（含端口），从路径读取仓库名和 tag 或 digest。Registry V2 的 manifest 和 blob 请求缺少有效的唯一 `ns` 时返回 400。OverlayBD 的原始 registry URL 已含源仓地址，可直接解析。Docker Hub 的 `registry-1.docker.io` 和 `index.docker.io` 按同一源仓 `docker.io` 寻址。

manifest 支持按 tag 或 digest 的 GET/HEAD。tag 映射或 manifest 读取失败（含缺失、超时、内容损坏）统一返回 404 MANIFEST_UNKNOWN，由客户端 resolver 尝试原 registry。

Docker 的 blob GET/HEAD 定位到 `meta/<digest>`。缺失时返回 404 BLOB_UNKNOWN，存储异常或摘要损坏返回 503。OverlayBD 的原始层入口解析内嵌 URL，以 info 的 size 生成带数字总长的 Content-Range，按块读取所需区间。对于 Kubernetes CDN 的 HTTPS 路径 `cdn.registry.k8s.io/containers/images/sha256:<hex>`，直接从路径提取 digest，忽略临时查询参数。Docker Hub 使用 `production.cloudfront.docker.com/registry-v2/docker/registry/v2/blobs/sha256/<前两位>/<hex>/data` 时，代理校验分片目录并按层 digest 读块。缺块时向 `/accelerator/` 后的完整 URL 请求所缺区间，保留转义路径和查询串，忽略旧 info 或 URL 映射里的源仓字段。未登记且无法定位 digest 的下载 URL 可直接转发。缺 info 时向同一地址获取层大小（registry HEAD，签名下载 URL 使用首字节 GET）。回源响应必须是长度和区间均正确的 206。返回部分数据后出错会中断传输。

## 构建与运行

在仓库根目录用 Go 1.26 和 C 编译器构建。将 `-I` 后的路径换成 `store_c.h` 所在目录，`-L` 后的路径换成 `libmooncake_store.so` 所在目录。

```sh
CGO_ENABLED=1 CGO_CFLAGS="-I/path/to/include" CGO_LDFLAGS="-L/path/to/lib" go build -tags mooncake -o image-mirror .
```

启动时，系统需要能找到 Mooncake 动态库及其依赖。如果它们位于非系统目录，将相应目录加入 `LD_LIBRARY_PATH`。配置好 Mooncake 地址后运行：

```sh
./image-mirror -listen "$MIRROR_LISTEN" -master "$MOONCAKE_MASTER" \
  -metadata "$MOONCAKE_METADATA" -local "$MOONCAKE_LOCAL_IP" --chunksize 256KiB
```

也可以用 `./image-mirror --config config/image-mirror.json` 启动。测试套件的 `./test.sh init` 会生成这个文件。手工部署时可使用如下 JSON：

```json
{
  "master": "127.0.0.1:22701",
  "metadata": "http://127.0.0.1:22704/metadata",
  "local": "127.0.0.1",
  "protocol": "tcp",
  "listen": "127.0.0.1:22408",
  "timeout": "10s",
  "chunksize": 262144,
  "read-workers": 4,
  "info-cache-entries": 4096
}
```

`master`、`metadata` 和 `local` 须在文件或命令行中提供。其余字段可省略，采用内置默认值。显式命令行参数优先，例如 `./image-mirror --config config/image-mirror.json --read-workers 8`。文件中的 `chunksize` 可写整数字节数或字符串 `"256KiB"`。配置在启动时读取，未知字段会报错。

`--protocol tcp` 选择 image-mirror 读取 Mooncake 对象时的传输协议，目前支持 TCP。省略该参数时默认使用 TCP。客户端启动时选择一次协议，所有读取 worker 共用该客户端。增加 UB、RDMA 等协议时，在 `internal/objectstore/mooncake/transport.go` 中添加对应的客户端初始化逻辑。

`--chunksize` 默认 256 KiB，支持 1 字节至 16 MiB，可用字节整数或 KiB、MiB 后缀。

并发读取参数：

- `--read-workers` 默认 4，范围 1–64。所有请求共享一个 Mooncake 客户端，每个 worker 有独立的 16 MiB 注册缓冲区。常驻读取缓冲区总量为 worker 数 × 16 MiB，大对象和 HTTP 响应另外占用内存。单个 Range 仍按块号顺序返回。
- `--info-cache-entries` 默认 4096。按原始层 digest 缓存从 Mooncake 成功解析的 blob 总长，容量满时淘汰最久未使用项。同一 digest 的并发首次查询合并，缺失、错误和回源得到的长度均不进入缓存。设为 0 可直接读取 Mooncake，便于对照测试。

缺块时使用 OverlayBD 请求携带的 HTTP(S) 下载地址，可跟随重定向。只有发往原 registry 的 blob 请求使用对应的 registry 凭证。

`-local` 是 SDK 客户端可达的本机地址。`-listen` 默认为 `127.0.0.1:5000`。普通协议测试可直接执行 `go test -race ./...`。

## 请求日志

套件将 mirror 标准错误输出写入 `logs/mirror.log`。可在拉取和运行容器时执行：

```sh
tail -f logs/mirror.log | grep --line-buffered -E 'mooncake_(read|result)|blob_info_cache|origin_(start|http|result)'
```

日志使用 klog 原生格式，行首包含级别、时间、进程号和 `文件.go:行号`，随后是事件名和结构化字段。`mooncake_read` 和对应的 `mooncake_result` 显示发起该次对象查询的同一行代码，例如 `blob.go` 中读取 chunk 的位置。按 `request_id` 关联同一次 HTTP 请求。字段 `client="docker"` 表示 Registry V2 入口，`client="overlaybd"` 表示 accelerator 入口。`mooncake_read` 在提交存储读取时打印完整 key 和操作（`get` 或 `size`），`mooncake_result` 记录 `hit`、`miss` 或 `error`。一次跨块 Range 会出现多个 chunk key；命中镜像站进程内的总长度缓存时会看到 `blob_info_cache`，并发请求共用一次 info 查询时可看到 `result="shared"`。

`origin_start` 给出触发回源的 key、主机、原因（`chunk_missing`、`info_missing` 或 `url_mapping_missing`）和回源区间。`origin_http` 记录已知 digest 的源站读取收到的 HTTP 状态，`origin_result` 记录本次回源结果。直转未知 digest 的下载请求在 `origin_result` 中记录上游状态（0 表示未收到响应）。日志省略下载路径、查询串和鉴权头。manifest 缺失时 mirror 返回 404，后续 Docker 自行回源的请求只能从 Docker 侧观测。

## 客户端配置

以下示例假设代理在沙箱内的 127.0.0.1:5000 监听。远端部署时替换为 VM 可达的地址。Docker 需启用 containerd image store 并使用会加载 hosts.toml 的 resolver。在其 Docker Hub 配置目录放置如下 hosts.toml。

```toml
server = "https://registry-1.docker.io"

[host."http://127.0.0.1:5000"]
  capabilities = ["pull", "resolve"]
```

### OverlayBD 的首次探测与本地 blob 缓存

这两项修改位于 OverlayBD v1.0.18 的 `overlaybd-tcmu`，可以搭配官方 overlaybd-snapshotter v1.4.5。自行部署时，在 v1.0.18 源码上应用补丁并编译 `overlaybd-tcmu`。测试套件已将定制二进制命名为 `bin/overlaybd-tcmu-registry-url`。[OverlayBD v1.0.18 补丁](tests/e2e/patches/overlaybd-v1.0.18-accelerator-cache.patch)

**手工部署**。将以下字段合并到 TCMU 实际加载的 `overlaybd.json`，确保运行账号可写缓存目录，然后重启 TCMU。示例使用测试机的 mirror 端口 `22888`。请将 `address` 换为从 TCMU 可达的 mirror 地址，保留结尾的 `/accelerator`。

```json
{
  "registryFsVersion": "v2",
  "p2pConfig": {
    "enable": true,
    "address": "http://127.0.0.1:22888/accelerator",
    "useRegistryUrl": true,
    "keepLocalCache": true
  }
}
```

| 定制开关 | 开启后的行为 |
| --- | --- |
| `p2pConfig.useRegistryUrl` | 要求启用 P2P、使用 RegistryFS v2 并配置 accelerator 地址。首次打开冷层时，TCMU 通过 mirror 请求第一个字节，从响应的 `Content-Range` 获取层总长。后续远端 Range 请求沿用同一个原始 registry blob URL，mirror 可稳定解析层 digest。关闭时沿用上游流程，TCMU 会先直连源仓解析实际下载地址，重定向可能使后续请求携带 CDN URL。 |
| `p2pConfig.keepLocalCache` | 在 P2P 路径前启用 `cacheConfig` 配置的本地 blob 缓存。读过的原始压缩层区间可被后续读取复用，命中该区间时无需再次请求 mirror 或 Mooncake。套件将它写入 `data/cache/`。`gzipCacheConfig` 单独控制 gzip 缓存。关闭此开关时，P2P 读取绕过本地 blob 缓存。 |

两个开关在补丁中均默认为 `false`。启用 `useRegistryUrl` 后，缺块回源、源仓鉴权和重定向由 image-mirror 处理，私有源仓的回源凭据需要配置在 mirror 侧。若 mirror 不可达或回源失败，TCMU 会向上层报告读取失败。

**验证**。测试机上首次打开 Alpine 原始层时，TCMU 日志记录了 `offset=0 count=1`，对应以下请求。随后读取其他区间时会使用相同的路径和新的 Range。

```http
GET /accelerator/https://registry-1.docker.io/v2/library/alpine/blobs/sha256:26089ff12bb135aa8812e1bf486b799444fdf6cac9f60bf694ac523fbb8ad19a HTTP/1.1
Host: 127.0.0.1:22888
Range: bytes=0-0
```

在套件中运行容器、实际读取层内文件时，可用以下命令查看 TCMU 发出的 Range 和 mirror 收到的请求。验证缓存时，先读一次冷区间，再重新打开同一层读取相同内容，对照 `data/cache/` 和两次读取期间新增的请求。单独执行 `docker pull` 不一定触发原始层数据读取。

```sh
grep -F 'registry accelerator GET' logs/overlaybd.log | tail
grep -F 'client="overlaybd"' logs/mirror.log | tail
du -sh data/cache
```

容器运行时配置见 [containerd Registry Hosts](https://github.com/containerd/containerd/blob/main/docs/hosts.md)。OverlayBD 请求格式见 [上游 RegistryFS](https://github.com/containerd/overlaybd/blob/main/src/overlaybd/registryfs/registryfs_v2.cpp)。
