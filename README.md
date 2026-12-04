# image-mirror

面向沙箱内 containerd 和 OverlayBD 的只读 turboOCIv1 镜像站。进程使用 Mooncake C++ SDK 的 TCP 客户端读取对象。部署在可信沙箱网络中，入口共享同一个预热命名空间，当前没有按调用者或仓库鉴权。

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

预热发布顺序、完整 key 规则和 BusyBox 的 Range 读取示例见 [Mooncake 镜像存储协议 V1](Mooncake镜像存储协议-V1.md)。

所有 key 共用固定的布局版本 `image-mirror/v1/`。代理和预热端自动生成下列后缀。升级前使用其他存储前缀的部署需要把对象迁移到该路径或重新预热。

| Key | Value |
| --- | --- |
| `ref/docker.io/library/ubuntu:latest` | 转换后的 manifest 或 image index 的 digest，纯文本，无换行 |
| `manifest/<digest>` | manifest 或 index 的原始 JSON 字节，摘要必须与 key 相符 |
| `meta/<digest>` | config 或单个 turboOCI 压缩元数据包的完整原始字节 |
| `blob/<digest>/data` | 原始压缩 layer 的完整字节，一个可驱逐对象。长度由 SDK 查询。 |
| `url/<sha256-digest>` | 可选重定向映射。摘要输入为 `scheme://host/escaped-path`，value 为 digest，兼容带 digest 的历史 JSON 对象 |

预热端校验摘要，用 hard pin 保留 ref、manifest 和 meta，最后发布 tag。整层对象需要 storage 的单个 segment 有足够连续空间。当前在 offset 分配器、TCP、内存副本上验证。镜像站以 SDK 的 `GetSize` 获取层长，缓存后用 `get_into_ranges` 读取 HTTP 请求指定的字节。超过单次读取窗口的请求会分段流式返回。对象缺失时按请求区间回源。

同一 V1 前缀内可渐进迁移。查询布局时优先检查 `data`，缺失则检查旧版 `blob/<digest>/info`，按原先的 `chunks/<B>/<i>` 规则读取历史数据。已缓存的旧布局在缓存淘汰或进程重启后重新选择。旧镜像站不能从新布局取层数据，先升级读取端再预热。config 和 turboOCI 元数据继续使用整对象读取。

Docker 客户端负责展开短名。在配置了 hosts.toml 的 Docker 28.5.2 上，`docker pull ubuntu:latest` 和 `docker pull docker.io/library/ubuntu:latest` 都向代理发出 `HEAD /v2/library/ubuntu/manifests/latest?ns=docker.io`。代理从 `ns` 读取源仓域名（含端口），从路径读取仓库名和 tag 或 digest。Registry V2 的 manifest 和 blob 请求缺少有效的唯一 `ns` 时返回 400。OverlayBD 的原始 registry URL 已含源仓地址，可直接解析。Docker Hub 的 `registry-1.docker.io` 和 `index.docker.io` 按同一源仓 `docker.io` 寻址。

manifest 支持按 tag 或 digest 的 GET/HEAD。tag 映射或 manifest 读取失败（含缺失、超时、内容损坏）统一返回 404 MANIFEST_UNKNOWN，由客户端 resolver 尝试原 registry。

Docker 的 blob GET/HEAD 定位到 `meta/<digest>`。缺失时返回 404 BLOB_UNKNOWN，存储异常或摘要损坏返回 503。OverlayBD 的原始层入口解析内嵌 URL，以层总长生成带数字总长的 Content-Range，按偏移读取所需区间。对于 Kubernetes CDN 的 HTTPS 路径 `cdn.registry.k8s.io/containers/images/sha256:<hex>`，直接从路径提取 digest，忽略临时查询参数。Docker Hub 使用 `production.cloudfront.docker.com/registry-v2/docker/registry/v2/blobs/sha256/<前两位>/<hex>/data` 时，代理校验分片目录并按层 digest 读取对象区间。原始层或历史分块缺失时向 `/accelerator/` 后的完整 URL 请求所缺区间，保留转义路径和查询串，忽略旧 info 或 URL 映射里的源仓字段。未登记且无法定位 digest 的下载 URL 可直接转发。整层对象和历史 info 均缺失时向同一地址获取层大小（registry HEAD，签名下载 URL 使用首字节 GET）。回源响应必须是长度和区间均正确的 206。返回部分数据后出错会中断传输。

## 构建与运行

有配套 C++ 头文件和 `libmooncake_store.so` 时，直接从第二步开始。以下命令在 Linux 上执行，Mooncake 构建选项按版本 `ad3e63a3` 验证。

### 1. 从 Mooncake 源码构建导出 C++ 接口的 libmooncake_store.so

准备与集群匹配的 Mooncake 源码、子模块和该版本的构建依赖。将 `MOONCAKE_SRC` 设为源码绝对路径，`SDK_BUILD` 使用独立目录。依赖安装在非系统目录时，沿用本机编译 Mooncake 所需的 CMake 搜索路径。

```sh
export MOONCAKE_SRC=/path/to/Mooncake
export SDK_BUILD="$PWD/build-mooncake-cpp"
cmake -S "$MOONCAKE_SRC" -B "$SDK_BUILD" -DCMAKE_BUILD_TYPE=Release \
  -DWITH_STORE=ON -DBUILD_SHARED_LIBS=ON -DWITH_STORE_C_SHARED=OFF \
  -DUSE_TCP=ON -DWITH_STORE_RUST=OFF -DBUILD_UNIT_TESTS=OFF -DCMAKE_EXPORT_COMPILE_COMMANDS=ON
cmake --build "$SDK_BUILD" --target mooncake_store --parallel 8
export SDK_LIBDIR="$SDK_BUILD/mooncake-store/src"
```

`BUILD_SHARED_LIBS=ON` 将 C++ 目标 `mooncake_store` 生成为共享库。`WITH_STORE_C_SHARED` 控制另一个只导出 `store_c.h` 接口的同名库，本次构建将它关闭。生成的 SDK 由 Store、传输引擎、Asio 等共享库组成，部署时动态加载器需要能找到它们。

### 2. 用已有的 C++ 共享库编译 image-mirror

进入 image-mirror 仓库根目录。使用 Go 1.26、C++20 编译器和与共享库匹配的开发头文件。使用现场 SDK 时，将 `SDK_LIBDIR` 设为 `libmooncake_store.so` 所在的绝对路径，将 `SDK_CXXFLAGS` 设为 SDK 提供的头文件搜索路径和 ABI、功能宏。如果 SDK 的 Asio 等依赖需要显式链接，将相应的 `-L`、`-l` 参数填入 `SDK_LDLIBS`。

例如，若 SDK 安装在 `/opt/mooncake`，`real_client.h` 位于 `include` 下，其余依赖头文件可从系统路径找到，可按以下方式设置。若使用第一步的产物，则使用下方的构建目录示例。

```sh
SDK_LIBDIR=/opt/mooncake/lib
SDK_CXXFLAGS="-I/opt/mooncake/include"
```

<details>
<summary>使用第一步的源码构建目录时，直接从中取得这些参数</summary>

下面从 CMake 为 `real_client.cpp` 生成的编译命令中复用头文件、宏和编译器参数，并链接该构建目录中的 Asio。

```sh
SDK_CXXFLAGS=$(python3 - "$SDK_BUILD/compile_commands.json" <<'PYFLAGS'
import json, shlex, sys
with open(sys.argv[1]) as f:
    entry = next(e for e in json.load(f) if e["file"].endswith("/real_client.cpp"))
args = shlex.split(entry["command"])
print(shlex.join(a for a in args[1:args.index("-o")] if a != "-Dmooncake_store_EXPORTS"))
PYFLAGS
)
SDK_LDLIBS="-L$SDK_BUILD/mooncake-common -lasio"
export LD_LIBRARY_PATH="$SDK_BUILD/mooncake-common${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
```

</details>

```sh
nm -D -C --defined-only "$SDK_LIBDIR/libmooncake_store.so" | grep -F 'mooncake::RealClient::get_into_ranges('
export LD_LIBRARY_PATH="$SDK_LIBDIR${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
CGO_ENABLED=1 CGO_CXXFLAGS="-O2 $SDK_CXXFLAGS" CGO_LDFLAGS="-L$SDK_LIBDIR ${SDK_LDLIBS:-}" \
  go build -tags 'mooncake,mooncake_cpp_shared' -o image-mirror .
ldd -r ./image-mirror
```

第一条命令应输出 Range 方法的定义。`go build` 会把 C++ 适配代码编入 image-mirror。`ldd -r` 应显示预期的 `libmooncake_store.so` 路径，且所有依赖和符号都能解析。首次接入一个 SDK 版本时，可对已预热的 layer 发起一次非零偏移 Range 请求，核对返回字节。

<details>
<summary>其他构建方式（单文件静态版和独立适配库）</summary>

### 单文件静态部署

以下命令在 Linux 构建机的仓库根目录执行，使用 Go 1.26、C/C++ 工具链、CMake 3.19+、pkg-config 和与集群匹配的 Mooncake SDK 源码。`MOONCAKE_SRC` 指向 SDK 源码，`SDK_STATIC_BUILD` 指向其构建目录。沿用 SDK 所需的依赖路径和 TCP 后端选项。

```sh
SDK_STATIC_BUILD="$PWD/build-mooncake-static"
cmake -S "$MOONCAKE_SRC" -B "$SDK_STATIC_BUILD" -DWITH_STORE=ON -DWITH_STORE_C_SHARED=ON \
  -DBUILD_SHARED_LIBS=OFF -DCMAKE_PROJECT_mooncake_INCLUDE="$PWD/native/mooncake/attach.cmake"
./native/mooncake/build-static.sh "$SDK_STATIC_BUILD" ./image-mirror
```

脚本复用 CMake 构建目录里的静态归档，使用 Go 的外部链接器把适配层、Mooncake Store、传输引擎、Asio 和系统依赖链接到同一个 ELF。`WITH_STORE_C_SHARED=ON` 用于启用此版 SDK 定义的 `asio_static` 目标。已有按上述选项配置的构建目录时，只需执行第二条命令。

构建机需要安装对应架构的静态开发库，包括 libstdc++、glibc、glog/gflags、yaml-cpp、jsoncpp、xxhash、zstd、liburing、numa、libibverbs、libcurl 及其静态依赖。脚本通过 `pkg-config --static` 获取 libcurl、glog 和 libibverbs 的传递依赖。库位于自定义目录时设置 `LIBRARY_PATH` 和 `PKG_CONFIG_PATH`。发行版的 .pc 文件遗漏私有依赖时，可通过 `IMAGE_MIRROR_EXTRA_LIBS` 补充链接参数。

部署时将生成的 `image-mirror` 复制到同架构的 Linux 服务器即可。可以用 `file ./image-mirror` 确认显示 `statically linked`，并用 `readelf -d ./image-mirror` 确认没有 `NEEDED` 条目。域名解析和 HTTPS 回源仍使用现场的 DNS 配置和 CA 证书。此构建方式已验证 Mooncake TCP 后端。

若需要原有共享库构建，在上述 CMake 配置后执行以下命令，部署时一并提供 `libimage_mirror_sdk.so` 及其动态依赖。

```sh
cmake --build "$SDK_STATIC_BUILD" --target image_mirror_sdk -j
export LD_LIBRARY_PATH="$SDK_STATIC_BUILD:${LD_LIBRARY_PATH:-}"
CGO_ENABLED=1 CGO_LDFLAGS="-L$SDK_STATIC_BUILD" go build -tags mooncake -o image-mirror .
```

</details>

### 启动镜像站

配置 Mooncake 地址后运行镜像站。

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

`--chunksize` 设置单次 SDK Range 的最大长度，读取历史分块时仍需与历史块大小一致。默认 256 KiB，支持 1 字节至 16 MiB，可用字节整数或 KiB、MiB 后缀。

并发读取参数：

- `--read-workers` 默认 4，范围 1–64。所有请求共享一个 Mooncake 客户端，每个 worker 有独立的 16 MiB 注册缓冲区。常驻读取缓冲区总量为 worker 数 × 16 MiB，大对象和 HTTP 响应另外占用内存。单个 Range 按偏移顺序返回。
- `--info-cache-entries` 默认 4096。按原始层 digest 缓存从 Mooncake 成功解析的 blob 总长，容量满时淘汰最久未使用项。同一 digest 的并发首次查询合并，缺失、错误和回源得到的长度均不进入缓存。设为 0 可直接读取 Mooncake，便于对照测试。

缺块时使用 OverlayBD 请求携带的 HTTP(S) 下载地址，可跟随重定向。只有发往原 registry 的 blob 请求使用对应的 registry 凭证。

`-local` 是 SDK 客户端可达的本机地址。`-listen` 默认为 `127.0.0.1:5000`。普通协议测试可直接执行 `go test -race ./...`。

## 请求日志

套件将 mirror 标准错误输出写入 `logs/mirror.log`。可在拉取和运行容器时执行：

```sh
tail -f logs/mirror.log | grep --line-buffered -E 'mooncake_(read|result)|blob_info_cache|origin_(start|http|result)'
```

日志使用 klog 原生格式，行首包含级别、时间、进程号和 `文件.go:行号`，随后是事件名和结构化字段。`mooncake_read` 和对应的 `mooncake_result` 显示发起该次对象查询的同一行代码，例如 `blob.go` 中读取层数据的位置。按 `request_id` 关联同一次 HTTP 请求。字段 `client="docker"` 表示 Registry V2 入口，`client="overlaybd"` 表示 accelerator 入口。`mooncake_read` 在提交存储读取时打印完整 key 和操作（`get`、`size` 或 `get_range`），`mooncake_result` 记录 `hit`、`miss` 或 `error`。一个大的 Range 可出现同一 data key 的多条 get_range 记录，offset 和 length 标识每次实际读取的范围；命中镜像站进程内的总长度缓存时会看到 `blob_info_cache`，并发请求共用一次布局查询时可看到 `result="shared"`。

`origin_start` 给出触发回源的 key、主机、原因（`layer_missing`、`chunk_missing`、`info_missing` 或 `url_mapping_missing`）和回源区间。`origin_http` 记录已知 digest 的源站读取收到的 HTTP 状态，`origin_result` 记录本次回源结果。直转未知 digest 的下载请求在 `origin_result` 中记录上游状态（0 表示未收到响应）。日志省略下载路径、查询串和鉴权头。manifest 缺失时 mirror 返回 404，后续 Docker 自行回源的请求只能从 Docker 侧观测。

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
