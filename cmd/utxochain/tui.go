package main

import (
	"github.com/spf13/cobra"
	"utxochain/internal/tui"
)

// The order of the three endpoints fixes the mapping to keys 1, 2 and 3. Only the
// first default endpoint follows --node.
//
// 三个地址的顺序决定按键 1、2、3 对应的节点。使用默认列表时，
// 只有第一个地址随 --node 改变。
func (cfg *settings) tuiCommand() *cobra.Command {
	var peers []string
	var address string
	cmd := command("tui", "Open an interactive terminal for three nodes", cobra.NoArgs, func(c *cobra.Command, _ []string) error {
		nodes := peers
		if len(nodes) == 0 {
			nodes = []string{cfg.node, "127.0.0.1:8102", "127.0.0.1:8103"}
		}
		return tui.Run(c.Context(), nodes, cfg.wallets, address)
	})
	cmd.Flags().StringSliceVar(&peers, "nodes", nil, "three comma-separated node addresses for A, B and C")
	cmd.Flags().StringVar(&address, "address", "", "wallet or reward address for mining and preview")
	return cmd
}
