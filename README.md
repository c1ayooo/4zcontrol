# 4zcontrol

4zrcin 的运行控制：一个 Go module，回答「什么时候必须停」。项目暂停的登记、恢复与审计在外壳的 `internal/lifecycle`，通知在 4znotify。

三个纯库：

- `runwindow`：运行窗口——启动时间、暂停时间与时区，跨午夜与夏令时
- `llmfail`：模型调用失败的分类；只有额度耗尽与请求超时触发暂停
- `wafpolicy`：识别到 WAF 之后的出站策略与定点暂停判定

`extension/` 是给 harness 的节点侧装配，承载需要在节点上生效的行为。

## 在 4zrcin 里的位置

- 外壳 [4zrcin](https://github.com/c1ayooo/4zrcin) 经 `go.mod` 的 `replace => ../4zcontrol` 引入：看门狗用失败分类决定是否暂停项目，项目设置里的运行窗口交给它判定。
- 引擎 cyber-harness 经 `extension/` 装配节点侧行为；纯库不依赖引擎。

## 构建与测试

```sh
go build ./...        # extension/ 需要同级检出的 ../cyber-harness
go vet ./...
go test ./...
```

## 文档

- [docs/4zcontrol.md](docs/4zcontrol.md)：每个包的输入、判定与原因码
- [AGENTS.md](AGENTS.md)：给编码 agent 的硬规则

## 许可

本仓以 AGPL-3.0 发布，见 [LICENSE](LICENSE)；移植来源见 [NOTICE](NOTICE)。
