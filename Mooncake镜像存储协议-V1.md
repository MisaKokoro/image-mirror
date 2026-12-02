# image-mirror 与预热端的 Mooncake 存储协议 V1

本文约定预热端写哪些对象，以及 image-mirror 如何从 Docker 或 OverlayBD 的请求定位这些对象。公共前缀固定为 `image-mirror/v1/`。Docker 使用 Registry V2 API，OverlayBD 的官方 `p2pConfig.address` 配置为镜像站的 `/accelerator` 地址，例如 `http://127.0.0.1:22888/accelerator`。

**实现状态**：开发分支 `feat/mooncake-registry-mirror` 已实现此布局。Docker 的 config 和 turboOCI 元数据包各自按 digest 整存，OverlayBD 原始层继续分块，总长度和稳定的原始仓库地址记录在 `blob/<D>/info`。

## 1. Key 总表

表中省略公共前缀。所有 digest 都保留算法和冒号，如 `sha256:<64 位小写十六进制>`。`R` 表示完整的源仓和仓库路径，如 `127.0.0.1:22886/obd-baseline`。`B` 是代理与预热端约定的原始层有效块大小，以十进制字节数编码（例如 `65536`）。块号 `i` 从 0 开始，用无前导零的十进制表示。


| Key 后缀                    | 何时生成                                         | Value                                                     | 保留策略                          |
| ------------------------- | -------------------------------------------- | --------------------------------------------------------- | ----------------------------- |
| `ref/<R>:<tag>`           | 发布一个有 tag 的镜像时                               | 转换后的 manifest 或 image index 的完整 digest，纯文本、无换行            | 保留当前映射，允许 tag 更新              |
| `manifest/<M>`            | 对 manifest 或 index 的原始 JSON 字节计算 digest 得到 M | 原始 JSON 字节；重新序列化可能改变 digest                               | pin；index 引用的子 manifest 也分别写入 |
| `meta/<D>`                | D 来自镜像 config 或转换后的 turboOCI 元数据包描述符         | 描述符指向的完整原始字节，包括完整的 config JSON 或整个压缩元数据包；每个 digest 对应一个对象 | pin 整个对象                      |
| `blob/<D>/info`           | 对原始压缩层 D 记录一次，与分块布局无关                        | JSON 含总字节数 `size`；新预热端同时写 `sourceRepositoryURL`，旧记录可以缺少此字段                  | pin                           |
| `blob/<D>/chunks/<B>/<i>` | 对原始压缩层 D 按 B 切块；B 取自 `--chunksize`           | 对应区间的原始字节，尾块保留实际长度                                        | 可以驱逐，缺失区间可回源                  |


常规拉取只用前五种 key 形式。分块按内容 digest 和块大小共享，info 按内容 digest 共享。标准 Registry V2 请求自带源仓；仅携带 digest 的已知重定向请求从 info 取得备用源仓。不同源仓的同名 tag 各有自己的 ref。

## 2. 怎样识别和写入数据

预热程序解析 manifest 时就知道每个 digest 的角色。以测试镜像 `127.0.0.1:22886/obd-baseline:warm` 为例，下表的 digest 为便于对照做了缩写，实际 key 使用完整值。


| 从哪里取得 digest                                                                   | 示例                     | 写入位置                                                                    |
| ------------------------------------------------------------------------------ | ---------------------- | ----------------------------------------------------------------------- |
| 转换后的 manifest 自身的摘要                                                            | `sha256:71a0c85d893a…` | JSON 写入 `manifest/<M>`，对外的 `ref/127.0.0.1:22886/obd-baseline:warm` 指向 M |
| `config.digest`                                                                | `sha256:68b24420aec3…` | 镜像 config 写入 `meta/<D>`                                                 |
| turboOCI 的 `layers[0].digest`                                                  | `sha256:159e4d4cbdc3…` | 转换后的压缩元数据包写入 `meta/<D>`，value 为完整压缩包                                    |
| 同一层的 `annotations["containerd.io/snapshot/overlaybd/turbo-oci/target-digest"]` | `sha256:f689492aecf5…` | 总长和原始源仓写入 `blob/<D>/info`，压缩字节写入 `blob/<D>/chunks/<B>/<i>`                   |


元数据包里的 `ext4.fs.meta`、`gzip.meta` 等文件保持原有打包形式。预热端校验描述符的大小和 digest，直接将该字节串作为 `meta/<D>` 的 value。

按 digest 写入的内容应支持幂等重试。先写入所需对象，确认所有 meta、原始层 info、manifest 和所需索引均已写入并按策略 pin 后，最后发布 tag 映射。若任一元数据对象因容量或缓冲区限制写入失败，本次预热报错，保留此前已发布的 tag 映射。pin 需要由预热程序和集群执行。

## 3. 对象大小与分块布局

**元数据整存。** `--chunksize` 只控制原始层。实测生成的 turboOCI 元数据包大小为 19,655,493 字节，按本协议作为一个 `meta/<D>` 对象写入。目标机在使用 offset 分配器和一个空闲的 256 MiB segment 时，通过 C SDK 将 16 MiB + 1 字节、64 MiB 和 256 MiB 的单对象成功写入、完整读回并验证摘要。生产环境的可写大小取决于分配器及单个 segment 的可用连续空间。

测试预热端按 value 长度注册缓冲区。代理读取大对象时按实际长度临时注册接收缓冲区，HEAD 只查询对象长度。代理一次处理一个 meta GET，以限制并发内存占用。目标机已通过新代理完整读回 19,655,493 字节的元数据包并核对摘要。

**原始层 info。** 新预热端按原始压缩层 digest 写入下列 UTF-8 JSON，使用 hard pin。下面是 ARM64 `registry.k8s.io/pause:3.10` 的实值。

```json
{"size":264141,"sourceRepositoryURL":"https://registry.k8s.io/pause"}
```

`size` 是压缩层总字节数，必须为非负整数。`sourceRepositoryURL` 取自能够供应该原始层的 registry，格式为 `scheme://host[:port]/repository`，包含完整仓库路径。其值不含 tag、digest、凭据、查询串或临时下载地址。reader 兼容仅包含 `size` 的旧记录并忽略未知字段。相同 digest 的不同分块布局及仓库共用一条 info。重复预热校验总长并保留已有备用源仓；升级旧记录时保留其他字段和 pin。对同一旧 key 的补字段迁移应由一个写入方执行，避免多个写入方并发覆盖。

**原始层 chunk。** 第 i 块的 value 是原始压缩层的字节区间 `[i*B, min((i+1)*B, N))`。块号为 `offset / B`（整数除法），块内偏移为 `offset % B`。例如 B=65536 且剩余数据足够时，第 1 块的首字节是原始偏移 65536，value 恰好占 65536 字节。预热端和代理按 `min(B, N - i*B)` 校验有效块长度。N=0 时写入 size 为 0 的 info，无需数据块。

## 4. 由请求定位 key


| 请求入口                                              | 定位与响应                                                                                                                                        |
| ------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------- |
| Docker `/v2/<repo>/manifests/<tag>?ns=<registry>` | 用 ns 和 repo 拼出 R，查 `ref/<R>:<tag>`，再查 `manifest/<M>`。按 digest 请求时直接查 manifest。对有效请求，映射或 manifest 读取失败返回 `404 MANIFEST_UNKNOWN`，由 Docker 尝试源仓 |
| Docker `/v2/<repo>/blobs/<D>?ns=<registry>`       | config 和各层元数据包均定位到单个 `meta/<D>`。HEAD 用 Mooncake 对象长度生成 Content-Length；完整 GET 返回整个 value。元数据缺失直接报错，由预热端恢复                                     |
| OverlayBD `/accelerator/<原始 registry blob URL>`               | 从 URL 取得协议、源仓、仓库路径和 D。读取 `blob/<D>/info` 的 `size` 字段取得 N，再用 `--chunksize` 和请求区间定位 `blob/<D>/chunks/<B>/<i>`。命中时直接返回所需字节，缺块时向可信源仓请求对应区间       |
| OverlayBD `/accelerator/https://cdn.registry.k8s.io/containers/images/<D>?rid=…` | 识别该 HTTPS 主机（含显式 443）及固定路径，校验完整 SHA-256，直接用 D 取 info 和分块。按请求 Range 读取，临时查询串不参与寻址。 |
| 其他非标准下载 URL | 若部署登记了稳定 URL 到 digest 的映射，可使用该映射。没有可信 digest 或映射的 URL 返回错误。只在主机和路径能唯一标识对象时使用忽略查询串的映射。 |



Docker 负责展开短名。例如镜像站收到 `/v2/library/ubuntu/manifests/latest?ns=docker.io`，对应 `ref/docker.io/library/ubuntu:latest`。直接 Registry V2 请求需要明确的源仓；代理不补默认仓库或 `library/`。对于普通 OCI 镜像在 Docker blob 入口的独立加速策略，本文只约定上述 turboOCI 发布流程。

**缺块选择源仓。** 标准 blob 请求使用请求携带的仓库；显式重定向映射带有仓库时使用映射中的仓库。对于已识别的 Kubernetes CDN 路径，优先使用 info 中的备用源仓，无需查询 URL 映射。旧 info 缺少备用源仓时可用已有的重定向映射补充。所有回源均受 `--origin-registries` 限制。若显式仓库未获得授权，不改用另一个仓库重试。mirror 将缺失区间发给 `<scheme>://<host>/v2/<repository>/blobs/<D>`，允许源仓重新签发下载地址。成功返回的区间只用于本次响应，不回写 Mooncake。若 info 和来源映射都不能提供仓库地址，且请求仅有 CDN URL，则无法补读缺失块。预热端保持转换器输出的 manifest 原始字节。

**OverlayBD 的首字节探测必须返回数字总长。** 已在启用 `p2pConfig` 的官方 TCMU v1.0.18 验证过：`bytes 0-0/*` 导致远端层打开失败。对总长 28,738,093 字节的层，正确响应为：

```http
HTTP/1.1 206 Partial Content
Content-Range: bytes 0-0/28738093
Content-Length: 1
```

代理可按 D 缓存已校验的 N，连续 Range 请求复用该长度。HEAD、后缀 Range（如 `bytes=-4096`）和越界判断使用同一个 N。若原始层 info 缺失，可从请求指向的可信源仓通过 HEAD 或带数字总长的 Range 响应获取 N。起点有效而终点超界时截到末尾；起点超界时返回 `416` 和 `Content-Range: bytes */N`。代理校验回源区间、总长及响应长度，已发送部分数据后发生错误则中断响应。回源目标通过代理参数 `--origin-registries` 配置，使用逗号分隔的 `scheme://host[:port]`。测试套件自动加入本机源仓。留空时仅能服务缓存命中。

## 5. 保持 V1 时的切换边界

- 根前缀继续使用 `image-mirror/v1/`。旧原始层 key 是 `blob/<D>/chunks/<i>`，新 key 多了 `<B>` 一级。两种 chunk value 都是原始字节。重新预热可给只有 `size` 的旧 info 补充 `sourceRepositoryURL`。通过旧 key 迁移块时须先核对旧布局的实际块大小。
- `ref` 和 `manifest` 的 key 保持原规则。新布局上线前，应针对已有 ref 将旧布局中的 config 和元数据包分别按 digest 校验并整存到 `meta/<D>`，并准备原始层的新分块 key，再切换读取端。若需要滚动升级，预热端需在过渡期同时供应旧、新读者依赖的布局。
- 确认旧代理退出后，再单独安排旧布局的回收。本文不触发迁移、删除或运行服务变更。