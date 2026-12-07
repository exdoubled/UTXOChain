package main

import (
	"github.com/spf13/cobra"
	"utxochain/internal/ledger"
	"utxochain/internal/node"
)

func (cfg *settings) compareCommand() *cobra.Command {
	var capacity int
	cmd := command("compare ADDRESS", "Compare ancestor and cluster selection on one pool snapshot", cobra.ExactArgs(1), func(c *cobra.Command, args []string) error {
		client, err := node.Dial(cfg.node)
		if err != nil {
			return err
		}
		result, err := client.Compare(c.Context(), node.CompareRequest{Address: args[0], Capacity: capacity})
		if err != nil {
			return err
		}
		return output(c, result)
	})
	cmd.Flags().IntVar(&capacity, "capacity", ledger.MaxBlockBytes, "maximum encoded block size in bytes")
	return cmd
}
