# oneAgent

用一套命令启动 Claude、Codex、agy，查看它们的状态和内容。支持 macOS 和 Linux。

```sh
go build -o oneagent ./cmd/oneagent

./oneagent run --engine codex --cwd /repo "修复失败的测试"
./oneagent list
./oneagent read --tail 20 S
./oneagent send S "顺便更新 README"
./oneagent stop S
```

所有 Session 都免审批运行：引擎可以不经确认就执行命令和修改文件。

设计和分期见 [docs/design.md](docs/design.md)。
