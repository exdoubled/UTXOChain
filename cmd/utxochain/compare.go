package main

import (
	"bytes"
	"fmt"
	"github.com/spf13/cobra"
	"io"
	"strconv"
	"text/tabwriter"
	"utxochain/internal/ledger"
	"utxochain/internal/mining"
	"utxochain/internal/node"
)

func (cfg *settings) compareCommand() *cobra.Command {
	var capacity int
	var jsonOutput bool
	cmd := command("compare ADDRESS", "Compare ancestor and cluster selection on one pool snapshot", cobra.ExactArgs(1), func(c *cobra.Command, args []string) error {
		client, err := node.Dial(cfg.node)
		if err != nil {
			return err
		}
		result, err := client.Compare(c.Context(), node.CompareRequest{Address: args[0], Capacity: capacity})
		if err != nil {
			return err
		}
		if jsonOutput {
			return output(c, result)
		}
		return compareTable(c.OutOrStdout(), result)
	})
	cmd.Flags().IntVar(&capacity, "capacity", ledger.MaxBlockBytes, "maximum encoded block size in bytes")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "print the comparison as JSON")
	return cmd
}

// compareTable lists every transaction in each cluster. A dash means the policy
// skipped it, so even transactions omitted by both policies stay visible.
//
// compareTable 按簇列出全部交易。短横线表示该策略未选入这笔交易，
// 两种策略都跳过的交易也会保留在表中。
func compareTable(out io.Writer, c mining.Comparison) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Tip %s (height %d), capacity %d bytes\n\n", c.Tip, c.TipHeight, c.Capacity)
	w := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "\tancestor\tcluster")
	fmt.Fprintf(w, "Fees\t%d\t%d\n", c.Ancestor.Fees, c.Cluster.Fees)
	fmt.Fprintf(w, "Block bytes\t%d\t%d\n", c.Ancestor.Bytes, c.Cluster.Bytes)
	fmt.Fprintf(w, "Transactions\t%d\t%d\n", len(c.Ancestor.Transactions), len(c.Cluster.Transactions))
	w.Flush()
	fmt.Fprintf(&buf, "Default selection: %s (%d fees, %d bytes)\n", c.Selected.Policy, c.Selected.Fees, c.Selected.Bytes)
	if len(c.Clusters) > 0 {
		fmt.Fprintln(&buf)
		positions := func(p mining.Preview) map[ledger.Hash]string {
			ranks := make(map[ledger.Hash]string, len(p.Transactions))
			for i, id := range p.Transactions {
				ranks[id] = strconv.Itoa(i + 1)
			}
			return ranks
		}
		ancestor, cluster := positions(c.Ancestor), positions(c.Cluster)
		fmt.Fprintln(w, "Group\tMethod\tAncestor rank\tCluster rank\tTransaction")
		for i, g := range c.Clusters {
			for _, id := range g.Transactions {
				a, b := ancestor[id], cluster[id]
				if a == "" {
					a = "-"
				}
				if b == "" {
					b = "-"
				}
				fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n", i+1, g.Method, a, b, id)
			}
		}
		w.Flush()
	}
	_, err := buf.WriteTo(out)
	return err
}
