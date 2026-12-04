# image-mirror 联调

在测试目录内执行 `./test.sh`。脚本管理独立的 Docker、containerd、registry、官方 OverlayBD 和 Go 代理。启动期间，宿主机的 `/etc/docker` 通过 bind mount 指向本套件的 `config/etc-docker`。Docker 通过其中的 hosts.toml 访问镜像站，OverlayBD 通过 p2pConfig 向同一端口的 `/accelerator` 入口请求原始层数据。

## 使用

```bash
./test.sh init --help
./test.sh init --local-mooncake
./test.sh start
./test.sh seed
./test.sh verify
./test.sh docker info --format '{{.DockerRootDir}} {{.Driver}}'
./test.sh docker ps -a
./test.sh status
./test.sh stop
```

`./test.sh docker` 将后续参数交给包内 Docker CLI，并指定本目录的 `state/docker.sock`。测试用源仓默认是 `127.0.0.1:22406`。例如启动并预热后，可执行以下命令。

```sh
./test.sh docker run --rm --network none 127.0.0.1:22406/library/busybox:1.36.1 /bin/busybox sha256sum /bin/busybox
```

测试 dockerd 通过 `http://127.0.0.1:7890` 访问公网，镜像站和本地 registry 直连。用原始短名可验证 manifest 未命中后 Docker 回退到 Docker Hub：

```sh
./test.sh docker pull busybox:1.36.1
```

运行期间，宿主机上的其他进程也会看到测试用的 `/etc/docker`。`./test.sh stop` 停止测试服务并解除本套件的 bind mount，宿主机原配置随即重新可见。

测试本分支时，将同次构建的 `libimage_mirror_sdk.so` 放入测试目录的 `lib/`，或通过 `./test.sh init --mooncake-lib-dir /path/to/sdk-libs` 指定动态库目录。

`./test.sh init --chunksize 1MiB` 将 mirror 的单次 Range 读取窗口设为 1 MiB。新预热层只有一个 data 对象，更换窗口无需重新预热。

## 单独运行 Mooncake

在测试目录执行以下命令可只启动本机 TCP master 和 256 MiB 内存 storage：

```bash
./mooncake.sh start
./mooncake.sh status
```

首次启动默认使用 22701 至 22705 这五个连续端口。`./mooncake.sh start --port-base 22721` 可选择另一组端口；后续启动沿用该选择。脚本等到 storage 注册成功才打印 master、metadata 和匹配的 `test.sh init` 命令。使用默认端口时，可以这样接入：

```bash
./test.sh init --master 127.0.0.1:22701 --metadata http://127.0.0.1:22704/metadata --local-ip 127.0.0.1
./test.sh start
./test.sh seed
./test.sh verify
./test.sh stop
./mooncake.sh stop
```

独立集群的 PID、配置和日志保存在 `standalone-mooncake/`。`test.sh stop` 后可以继续使用该集群。`mooncake.sh stop` 会释放本次实例的内存对象，下次使用测试 fixture 时重新 seed。

查看这个独立集群的服务端 INFO 日志：

```sh
./mooncake.sh logs                # master 和 storage 各最近 30 行
./mooncake.sh logs master -n 100
./mooncake.sh logs storage -f     # 追加显示，Ctrl-C 退出查看
```

命令按运行中进程的 PID 核对 `standalone-mooncake/logs/mooncake_master.INFO` 和 `standalone-mooncake/logs/mooncake-transfer-engine.INFO` 的实际文件。该目录的 `master.log`、`storage.log` 记录标准输出和标准错误，可用于排查启动问题。套件顶层 `logs/mooncake-transfer-engine.INFO` 还会被使用 Mooncake SDK 的 image-mirror 和预热进程更新。连接其他机器上部署的集群时，服务端日志需到对应 master 和 storage 节点查看。

## 连接外部 Mooncake

```bash
./test.sh init --master "$MOONCAKE_MASTER" --metadata "$MOONCAKE_METADATA" \
  --local-ip "$MOONCAKE_LOCAL_IP"
./test.sh start
```

`start` 在外部模式只连接配置的集群。本地模式另起专用的 master 和 storage。两种模式都由显式的 `seed` 命令写入测试数据。使用已有预热数据时可直接调用 `./test.sh docker pull`。验证自带 fixture 时使用独立测试集群，`seed` 会写入 turboOCI 的 manifest、整块元数据及原始层对象。obd-baseline 用例有意省略一个原始层用于回源测试。

## 初始化与配置

`options.json` 保存参数。停止服务后重复运行 `init`，未指定的参数沿用上一次值。迁移旧配置时继承 master、metadata、本机 IP、SDK 库目录、源仓与设备参数；旧 pool 字段在本次初始化后移除。首次全新初始化默认使用本地 Mooncake。切回本地模式用 `--local-mooncake`。

| init 参数 | 用途 |
| --- | --- |
| `--chunksize`（兼容 `--chunk-size`） | 代理单次读取窗口，默认 256 KiB。接受字节整数或 KiB、MiB 后缀，范围为 1 字节至 16 MiB |
| `--mirror-listen-host`、`--mirror-port`、`--timeout` | image-mirror 监听地址、端口和单次读取超时 |
| `--registry-listen-host`、`--registry-port` | 测试源仓监听地址与端口 |
| `--tcmu-proxy` | TCMU 出站 HTTP CONNECT 代理，如 `http://127.0.0.1:7890`，默认直连 |
| `--docker-proxy` | 测试 dockerd 与 mirror 的公网代理（mirror 优先使用现有代理环境变量），默认 `http://127.0.0.1:7890` |
| `--api-port`、`--device-tenant` | 官方 TCMU 的本地服务端口与 snapshotter 设备 tenant |
| `--master`、`--metadata`、`--local-ip`、`--mooncake-lib-dir` | 外部集群和 SDK 客户端配置 |
| `--local-port-base` | 自建 Mooncake 使用的五个连续端口，默认从 22401 开始 |

`init` 生成 `config/image-mirror.json`、客户端配置、测试源仓配置及 `config/etc-docker/certs.d/` 下的 hosts.toml。`start` 按已保存的选项重新生成服务配置，已有 hosts.toml 保留手动编辑。再次执行 init 会按参数重新生成默认和测试源仓的 hosts.toml。`doctor` 检查组件、动态库和 dockerd 配置。`stop` 使用记录的 PID 和进程启动时间定位本目录的进程。验证输出位于 `results/`，组件日志位于 `logs/`。

脚本用于已准备好 ARM64 软件包和测试镜像的联调目录。bin/ 下需有 image-mirror、两套官方组件和包内运行时。预热脚本使用 Mooncake Python SDK 的 hard pin 和 upsert_from；可以安装对应版本的 wheel，也可使用验证机已有的 build-mooncake/mooncake-integration 扩展。本地 Mooncake 程序、SDK 及补充的 turboOCI gzip fixture 使用验证机父目录下的构建和数据。三个容器用例分别校验从源仓拉取的 BusyBox、预热的 turboOCI 镜像以及由源仓提供的原始 OCI 镜像。重复运行会复用 Docker 与 OverlayBD 本地缓存。

## 将首次探测和读块统一发送到 image-mirror

在定制 OverlayBD v1.0.18 分支 `feat/registry-url-accelerator` 中，`p2pConfig.useRegistryUrl` 默认为 false。也可在官方 v1.0.18 源码目录应用套件的 `patches/overlaybd-v1.0.18-accelerator-cache.patch` 获得这两项改动。测试目录须将该源码编译出的 `overlaybd-tcmu` 安装为 `bin/overlaybd-tcmu-registry-url`。停止套件后执行：

```sh
./test.sh init --tcmu-registry-url --tcmu-proxy ''
./test.sh start
```

套件为该定制二进制同时设置 `p2pConfig.keepLocalCache=true`。TCMU 将读取过的原始压缩层区间缓存在 `data/cache`，再次打开层时可复用。首次打开冷层时，RegistryFS v2 向 `/accelerator/https://<registry>/v2/<repo>/blobs/<digest>` 请求 `Range: bytes=0-0`，后续未命中本地 blob 缓存的 Range 使用同一地址。代理从 Mooncake 查询层长并按偏移读取；缺块时由代理处理源仓鉴权和重定向。私有仓库缺块回源需要为 image-mirror 配置源仓凭据。该模式要求 accelerator 可用，失败时由 TCMU 向上层报告读错误。停止套件后可用 `./test.sh init --no-tcmu-registry-url --tcmu-proxy http://127.0.0.1:7890` 选回官方二进制和原有链路。

## TCMU 首次源仓探测使用出站代理

在已停止的套件执行 `./test.sh init --tcmu-proxy http://127.0.0.1:7890`，再执行 `./test.sh start`。设置保存在 `options.json`，使用 `./test.sh init --tcmu-proxy ''` 可恢复直连。测试机已在套件 `lib/` 备好 proxychains-ng 4.17 的 `libproxychains4.so`。其他机器可安装系统库，或将同架构的库放入套件 `lib/`。

启动器仅为官方 TCMU 进程加载 proxychains-ng，并将配置写到 `config/tcmu-proxychains.conf`。源仓探测和鉴权等远端 TCP 连接经 CONNECT 代理，回环地址及套件明确配置的 mirror、registry 地址直连。首次打开层可用 `grep -F '[proxychains] Strict chain' logs/tcmu.log | tail` 查看出站连接；`logs/overlaybd.log` 中的 `p2p_url` 表示随后进入 accelerator。此方式保留原始镜像引用和 TLS，在该官方二进制上域名也可能先经主机 DNS 解析，出站连接日志可显示目标 IP。

## 按原始镜像名转换并预热

在 suite 的 registry、Mooncake 和 image-mirror 就绪后执行：

```sh
./test.sh seed registry.k8s.io/pause:3.9 docker.io/library/alpine:3.21
./test.sh docker pull registry.k8s.io/pause:3.9
./test.sh docker pull docker.io/library/alpine:3.21
```

该命令使用 skopeo 选取 linux/arm64 源 manifest，在本套件的 registry 内调用官方 convertor 生成 turboOCI。原始层 digest 须在复制和转换中保持一致。每个镜像的 config、turboOCI 元数据、原始压缩层的 info 及所有 chunk 写完后，脚本按转换器输出的原始字节写入 manifest，最后发布原镜像名的 ref。每个镜像独立发布。输出的 digest 应等于同名 Docker pull 的 Digest；这可以区分代理返回的转换镜像和 Docker 回退取得的源镜像。

Mooncake 重启、套件的 `registry-data/` 仍在时，可以离线恢复上次暂存的版本：

```sh
./test.sh seed --cached registry.k8s.io/pause:3.9 docker.io/library/alpine:3.21
```

要跟踪源仓 tag 的更新，可重新执行不带 `--cached` 的 seed 命令。脚本会到源仓解析当前 tag；若对应的源 manifest digest 已在套件 registry 里转换过，就复用转换结果并重新写入 Mooncake。公网访问复用套件代理配置，私有源仓可先用 skopeo login 登录。该方式发布单平台 manifest，宿主机需要 skopeo 和带运行时工具的官方 convertor，Mooncake 需有空间容纳待测数据。无参数 seed 继续使用原有 fixture。

## 仅预热 turboOCI BusyBox

当 `fixture/turbo-busybox/manifest.json` 存在时，本套件使用 ARM64 BusyBox 单镜像用例。测试源 registry 的 `library/busybox:1.36.1` 须提供原始 OCI manifest 和原始压缩层。使用官方 convertor 对该源镜像执行 `--turboOCI` 转换，再用 `skopeo copy --preserve-digests` 将转换标签导出至 `dir:fixture/turbo-busybox`。拷贝 fixture 时保留 `fixture/image.json` 中预期的 BusyBox 二进制摘要。

该模式的 `seed` 按原始字节保存转换器输出的 manifest，以该文件的 SHA-256 发布 `ref/docker.io/library/busybox:1.36.1`。config 和元数据包整存，原始层 info 只记录总长，全部原始 chunk 均预热。使用 BusyBox 短名创建新快照时，TCMU 首次探测需要直连 Docker Hub 的原始压缩层。`verify` 验证 Range、短名拉取的摘要及容器内文件校验。可手动执行：

```sh
./test.sh docker pull busybox:1.36.1
./test.sh docker run -it --rm busybox:1.36.1 sh
```
