# httpping

## *我完全不会 Go 语言，仓库内容 100% GPT 5.4 Vibe Coding*

一个尽量只依赖 Go 标准库的 CDN HTTP 延迟测速工具。

它面向这样的场景：

- 目标地址是某个 IP 或域名
- TLS 握手时希望指定独立的 SNI
- HTTP GET 请求时希望指定独立的 Host 头
- 希望精确观察单次请求的详细耗时，以及多次请求的平均结果

## 当前能力

- 支持 `target`、`SNI`、`Host` 三个核心参数
- 只提供 `target` 时，自动用目标主机名同时填充 SNI 和 Host
- 只提供 `SNI` 或 `Host` 其中一个时，自动补全另一个为同样的值
- 支持 `target` 作为 flag 或位置参数，且允许参数写在 target 前后
- 目标未写 scheme 时默认按 `https://` 处理，但显式指定 `:80` 端口时默认按明文 HTTP 处理
- 支持 `-notls` 强制关闭 TLS
- 支持 `-insecure` 在保留 TLS 的前提下跳过证书校验
- 支持 warm up，请求默认关闭；开启后默认执行 1 次，也可以单独指定次数
- 支持多次测速
- 默认多次测速按 `1s` 间隔发起，请求之间允许重叠
- 支持通过 `-i` / `--interval` 指定发起间隔
- 当 `interval` 为负值时，切换为严格串行模式，只有当前请求完成或超时后才会开始下一个请求
- 默认使用 GET 请求
- 支持输出详细阶段耗时：`dns`、`tcp`、`tls`、`first byte`、`total`
- 支持输出正式测速的平均值、最小值、最大值
- 对非 `200` / `204` 状态码给出提醒，便于识别探测接口是否符合预期

## 功能总结

- **请求目标控制**
  - `dial addr` 决定实际 TCP 连接到哪里
  - `host header` 决定 HTTP 层访问哪个站点
  - `tls sni` 决定 TLS 握手时向对端声明哪个服务名
  - 这三个维度可以组合使用，适合 CDN、四层转发、回源前探测等场景

- **TLS / 非 TLS 模式**
  - 默认支持 HTTPS 探测
  - 显式写 `:80` 且未带 scheme 时，默认按 HTTP 探测
  - `-notls` 可强制禁用 TLS
  - `-insecure` 可在保留 TLS 的情况下忽略证书校验失败，适合测试自签证书、临时证书或证书名不匹配的场景

- **多次测速模型**
  - `-n` 控制正式测速次数
  - `-warmup` / `-warmup-count` 控制预热次数，预热结果不参与统计
  - `-i` / `--interval` 控制每次正式测速的发起间隔
  - 正间隔表示按固定节奏发起请求，请求之间允许重叠
  - 负间隔表示严格串行，更适合排查单连接/单链路的稳定性

- **输出与统计**
  - 单次输出会展示连接参数、TLS 模式、状态码、分阶段耗时和响应体大小
  - 汇总输出会给出 `first byte` 和 `total` 的平均值、最小值、最大值
  - 这套输出既适合人工排查，也适合后续扩展成结构化输出

## 参数

- `-target`：目标地址，支持 `http://` 或 `https://`；如果省略 scheme，默认按 `https://` 处理
- `-host`：发送请求时使用的 HTTP Host 头
- `-sni`：TLS 握手时使用的 SNI
- `-insecure`：仍然使用 TLS，但跳过证书校验
- `-notls`：强制使用明文 HTTP，不进行 TLS 握手
- `-n`：正式测速次数，默认 `1`
- `-i` / `--interval`：多次测速的发起间隔，默认 `1s`；负值表示严格串行
- `-warmup`：开启 warm up；如果没有额外指定次数，则默认执行 `1` 次
- `-warmup-count`：warm up 次数，`>0` 时会隐式开启 warm up
- `-timeout`：单次请求超时时间，默认 `10s`

`target` 同时支持 flag 和位置参数，下面两种写法等价：

```bash
go run ./cmd/httpping -target https://1.2.3.4/
go run ./cmd/httpping https://1.2.3.4/
```

位置参数和选项可以前后混合，例如下面写法同样有效：

```bash
go run ./cmd/httpping https://1.2.3.4/ -host cdn.example.com -n 3
```

## 示例

只提供目标地址：

```bash
go run ./cmd/httpping https://1.2.3.4/
```

此时程序会自动把 `Host` 和 `SNI` 都补成 `1.2.3.4`。

对某个 CDN IP 指定 Host，SNI 会自动补成相同值：

```bash
go run ./cmd/httpping -host cdn.example.com https://1.2.3.4/
```

手工同时指定 Host 和 SNI：

```bash
go run ./cmd/httpping -host cdn.example.com -sni tls.example.com https://1.2.3.4/
```

执行 5 次测速，前置 warm up 2 次：

```bash
go run ./cmd/httpping -n 5 -warmup-count 2 https://1.2.3.4/
```

执行 5 次测速，每隔 200ms 发起一个请求，请求之间允许重叠：

```bash
go run ./cmd/httpping -n 5 -i 200ms https://1.2.3.4/
```

使用负间隔，严格串行执行多次测速：

```bash
go run ./cmd/httpping -n 5 --interval=-1ms https://1.2.3.4/
```

指定 `80` 端口且未写 scheme 时，默认按明文 HTTP 处理：

```bash
go run ./cmd/httpping 1.2.3.4:80
```

使用 TLS，但允许不受信任证书：

```bash
go run ./cmd/httpping -insecure https://1.2.3.4/
```

强制关闭 TLS：

```bash
go run ./cmd/httpping -notls https://1.2.3.4/
```

## 输出说明

每次测量会输出：

- `target`：最终实际使用的完整 URL
- `dial addr`：实际建立 TCP 连接的地址
- `host header`：HTTP 请求里的 Host
- `tls sni`：TLS 握手里使用的 SNI；如果当前是 HTTP，则显示未使用
- `tls verify`：当前是严格校验证书、跳过校验，还是完全未使用 TLS
- `count`：正式测速次数
- `interval`：正式测速的发起间隔；如果显示 `serial`，表示严格串行
- `warm up`：预热次数
- `timeout`：单次请求超时时间
- `dns`：DNS 查询耗时
- `tcp`：TCP 建连耗时
- `tls`：TLS 握手耗时
- `first byte`：请求写出后到收到首字节响应的耗时
- `total`：从发出请求到响应体读取完成的总耗时
- `body bytes`：本次响应体总字节数

如果目标返回的状态码不是 `200` 或 `204`，程序会输出提醒，表示测速结果可以参考，但目标服务可能没有按预期提供探测接口。

## 下一步计划

下一步准备增加“TLS 握手后的单独延迟测试”能力，重点考察复用连接时的请求延迟。

预期目标：

- 在首次请求完成 TCP + TLS 建链后，保持连接复用
- 基于同一条已建立的连接，再发起后续 HTTP 请求
- 单独观测“跳过 DNS / TCP / TLS 后”的请求往返延迟
- 用于区分：
  - 首次冷连接延迟
  - TLS 握手成本
  - 连接复用后的纯请求处理延迟

这个功能完成后，工具将可以同时回答两类问题：

- 首次建立连接访问一个 CDN 节点要多长时间
- 在连接已经建立、TLS 已完成的情况下，后续请求本身有多快

这对于分析 CDN 边缘节点、站点首包表现、连接池复用收益会非常有帮助。

## 构建

```bash
go build ./cmd/httpping
```
