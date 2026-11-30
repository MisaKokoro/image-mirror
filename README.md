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

所有 key 均以 `<prefix>/` 开头，默认前缀为 `image-mirror/v1`。下表列出剩余部分。

| Key | Value |
| --- | --- |
| `ref/docker.io/library/ubuntu:latest` | 转换后的 manifest 或 image index 的 digest，纯文本，无换行 |
| `manifest/<digest>` | manifest 或 index 的原始 JSON 字节，摘要必须与 key 相符 |
| `blob/<digest>/info` | JSON，如 `{"size":1048577,"chunkSize":262144,"origin":"https://registry-1.docker.io/library/ubuntu"}` |
| `blob/<digest>/chunks/<i>` | 第 i 块原始字节。块号从 0 开始，用十进制表示，尾块保留实际长度 |
| `url/<sha256-digest>` | 可选。对使用稳定、唯一对象路径的存储重定向，取 `scheme://host/escaped-path` 的 SHA-256 作 key，value 为该 blob 的 digest。查询串中的临时签名不参与寻址 |

原始压缩层、config 和 turboOCI 元信息均按各自的 blob digest 分块。原始层的 `origin` 是能按同一 digest 取回相同字节的 registry 仓库 URL。源站凭证按代理进程的 Docker 凭证配置读取。转换生成的 blob 省略 `origin`。固定同一前缀及 digest 的分块大小，每个对象最多 16 MiB。预热时先写数据、info 及 manifest，最后发布 ref。保留生成的元信息、ref、manifest 及 blob info，只有可回源的层块适合淘汰。

manifest 支持按 tag 或 digest 的 GET/HEAD。tag 缺失返回 404，供客户端向原 registry 拉取。Blob GET 支持完整内容或单一 HTTP byte range；HEAD 只读取 info。代理流式返回跨块请求，缺块时只向预热记录指定的源仓请求所需区间，校验 206、Content-Range 和实际长度。生成的元信息缺块会使本次读取失败，需要预热端恢复。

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
  -metadata "$MOONCAKE_METADATA" -local "$MOONCAKE_LOCAL_IP" -prefix "$MIRROR_PREFIX"
```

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
