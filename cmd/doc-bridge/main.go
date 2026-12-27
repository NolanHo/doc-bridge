package main

import (
	"context"
	"os"

	"github.com/NolanHo/doc-bridge/internal/backend"
	"github.com/NolanHo/doc-bridge/internal/cli"
	"github.com/NolanHo/doc-bridge/internal/feishu"
	"github.com/NolanHo/doc-bridge/internal/siyuan"
)

func main() {
	reg := backend.NewRegistry()
	reg.Register("siyuan", func() backend.Backend { return siyuan.NewBackend("", "") })
	reg.Register("feishu", func() backend.Backend { return feishu.NewBackend() }, "lark")

	os.Exit(cli.Run(context.Background(), reg, os.Args[1:]))
}
