# image-mirror

面向沙箱内 containerd 和 OverlayBD 的只读 turboOCIv1 镜像站。进程使用 Mooncake C SDK 的 TCP 客户端读取对象。部署在可信沙箱网络中，入口共享同一个预热命名空间，当前没有按调用者或仓库鉴权。

## 代码结构

根目录的 `main.go` 组装存储、回源客户端和 HTTP 服务，也是现有构建命令的入口。

| 包 | 职责 |
| --- | --- |
| `internal/registryhttp` | 解析 Registry V2 和 OverlayBD 请求、处理 HTTP Range 与响应状态，管理已开始的响应流。 |
| `internal/catalog` | 维护预热 key 和元数据格式，解析 tag、校验 manifest，按需拼接缓存和源站字节。 |
| `internal/objectstore` | 定义只读对象接口和对象大小上限。缺失对象通过 `fs.ErrNotExist` 表示。 |
| `internal/objectstore/mooncake` | 管理原生 SDK、注册缓冲区及其生命周期，实现对象读取。 |
| `internal/upstream` | 打开源仓 blob，处理 registry 鉴权与 Range 响应校验。 |

接入另一种对象存储时实现 `objectstore.Reader`，并在启动入口注入。扩展回源方式时实现 `catalog.OpenOrigin` 和 `catalog.RangeReader`。协议测试通过 HTTP 入口运行，分块读取可在 `catalog` 中独立验证。

## 预热端存储约定

所有 key 共用固定的布局版本 `image-mirror/v1/`。代理和预热端自动生成下列后缀。升级前使用其他存储前缀的部署需要把对象迁移到该路径或重新预热。

| Key | Value |
| --- | --- |
| `ref/docker.io/library/ubuntu:latest` | 转换后的 manifest 或 image index 的 digest，纯文本，无换行 |
| `manifest/<digest>` | manifest 或 index 的原始 JSON 字节，摘要必须与 key 相符 |
| `blob/<digest>/info` | JSON，如 `{"size":1048577,"chunkSize":262144}` |
| `blob/<digest>/chunks/<i>` | 第 i 块原始字节。块号从 0 开始，用十进制表示，尾块保留实际长度 |
| `origin/<registry>/<repository>/<digest>` | 该仓库提供此原始 blob 的协议，纯文本 `http` 或 `https` |
| `url/<sha256-digest>` | 可选。对使用稳定、唯一对象路径的存储重定向，取 `scheme://host/escaped-path` 的 SHA-256 作 key，value 为含 `digest` 和 `repository`（如 `docker.io/library/ubuntu`）的 JSON 对象，兼容旧的纯 digest 映射。查询串中的临时签名不参与寻址 |

原始压缩层、config 和 turboOCI 元信息均按各自的 blob digest 分块。预热端为每个能够按 digest 提供相同原始字节的仓库写入独立的 `origin` 记录。源站凭证按代理进程的 Docker 凭证配置读取。原始层还可以在 `blob/<digest>/info` 中记录 `origin` 仓库 URL（如 `https://registry.example/team/app`）。当它与本次请求仓库一致时，缺块直接使用该 URL 回源，省去一次 Mooncake 查询。仓库级来源记录支持共享层及整个 blob 布局缺失时的回源。转换生成的 blob 省略这两种来源记录。代理和预热端使用相同的 `--chunksize`。代理用启动参数计算块号（字节偏移除以块大小，向下取整）及块内偏移。`info.chunkSize` 如有记录，用于核对预热布局；与启动值冲突时，该 blob 请求返回 HTTP 503。调整参数时，先按新块大小准备对应数据，再切换代理。预热时先写数据、info 及 manifest，最后发布 ref。保留生成的元信息、ref、manifest、origin 及 blob info，只有可回源的层块适合淘汰。

Docker 客户端负责展开短名。在配置了 hosts.toml 的 Docker 28.5.2 上，`docker pull ubuntu:latest` 和 `docker pull docker.io/library/ubuntu:latest` 都向代理发出 `HEAD /v2/library/ubuntu/manifests/latest?ns=docker.io`。代理从 `ns` 读取源仓域名（含端口），从路径读取仓库名和 tag 或 digest。Registry V2 的 manifest 和 blob 请求缺少有效的唯一 `ns` 时返回 400。OverlayBD 的原始 registry URL 已含源仓地址，可直接解析。Docker Hub 的 `registry-1.docker.io` 和 `index.docker.io` 按同一源仓 `docker.io` 寻址。

manifest 支持按 tag 或 digest 的 GET/HEAD。tag 映射或 manifest 读取失败（含缺失、超时、内容损坏）统一返回 404 MANIFEST_UNKNOWN，由客户端 resolver 尝试原 registry。

Blob GET 支持完整内容或单一 HTTP byte range。正常的 HEAD 只读取 info。原始层缺块时，代理向源仓读取缺失区间，校验 206、Content-Range 和长度，并将数据返回客户端。原始层的 info 也缺失时，通过保留的仓库来源记录定位源站，先 HEAD 获取长度，再按 Range 读取。turboOCI 元数据缺块时返回 503；若部分响应已经发出则中断传输。info 和来源记录都不存在时返回 404 BLOB_UNKNOWN。这两种元数据缺失情况都不访问源站。

## 构建与运行

需要 Go 1.26、C 编译器、Mooncake 的 `store_c.h` 和 `libmooncake_store.so`。在当前验证机的仓库目录执行以下命令。

```sh
export PATH="/usr/local/go/bin:$PATH"
sdk_root="$(cd .. && pwd)"
export CGO_CFLAGS="-I$sdk_root/mooncake/mooncake-store/include"
export CGO_LDFLAGS="-L$sdk_root/build-mooncake/mooncake-store/src/shared"
export LD_LIBRARY_PATH="$sdk_root/build-mooncake/mooncake-store/src/shared:$sdk_root/build-mooncake/mooncake-common:$sdk_root/deps/mooncake/root/usr/lib64${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
go build -tags mooncake -o image-mirror .
./image-mirror -listen "$MIRROR_LISTEN" -master "$MOONCAKE_MASTER" \
  -metadata "$MOONCAKE_METADATA" -local "$MOONCAKE_LOCAL_IP" --chunksize 256KiB
```

`--chunksize` 默认 256 KiB，支持 1 字节至 16 MiB，可用字节整数或 KiB、MiB 后缀。

`-local` 是 SDK 客户端可达的本机地址。`-listen` 默认为 `127.0.0.1:5000`。普通协议测试可直接执行 `go test -race ./...`。

## 客户端配置

以下示例假设代理在沙箱内的 127.0.0.1:5000 监听。远端部署时替换为 VM 可达的地址。Docker 需启用 containerd image store 并使用会加载 hosts.toml 的 resolver。在其 Docker Hub 配置目录放置如下 hosts.toml。

```toml
server = "https://registry-1.docker.io"

[host."http://127.0.0.1:5000"]
  capabilities = ["pull", "resolve"]
```

将以下字段合并到 OverlayBD 配置。代理处理 `/<原始 blob URL>` 的 Range 请求。客户端版本若先访问源站以探测 URL 或鉴权，源站也需要从 VM 可达。

```json
{"p2pConfig":{"enable":true,"address":"http://127.0.0.1:5000"}}
```

容器运行时配置见 [containerd Registry Hosts](https://github.com/containerd/containerd/blob/main/docs/hosts.md)。OverlayBD 请求格式见 [上游 RegistryFS](https://github.com/containerd/overlaybd/blob/main/src/overlaybd/registryfs/registryfs_v2.cpp)。
