// Command utxochain runs a local node or connects to one as a client. Wallet keys
// stay in the client directory when the target node changes.
//
// utxochain 既能启动本地节点，也能作为客户端连接节点。切换目标节点时，
// 钱包密钥仍保留在客户端目录中。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"utxochain/internal/ledger"
	"utxochain/internal/node"
	"utxochain/internal/wallet"
)

type settings struct{ node, wallets string }

func output(c *cobra.Command, v any) error {
	enc := json.NewEncoder(c.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
func group(name, help string) *cobra.Command {
	return &cobra.Command{Use: name, Short: help, Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return c.Help() }}
}
func command(use, help string, args cobra.PositionalArgs, run func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{Use: use, Short: help, Args: args, RunE: run}
}
func rootCommand() *cobra.Command {
	cfg := &settings{}
	root := &cobra.Command{Use: "utxochain", Short: "Local multi-node UTXO blockchain"}
	root.SilenceUsage = true
	root.SilenceErrors = true
	root.PersistentFlags().StringVar(&cfg.node, "node", "127.0.0.1:8101", "target node address")
	root.PersistentFlags().StringVar(&cfg.wallets, "wallet-dir", "data/wallets", "local signing key directory")
	cfg.install(root)
	root.AddCommand(cfg.tuiCommand())
	return root
}
func (cfg *settings) install(root *cobra.Command) {
	nodes := group("node", "Run a node")
	var listen, dir string
	var peers []string
	start := command("start", "Serve a local node", cobra.NoArgs, func(c *cobra.Command, _ []string) error { return node.Serve(c.Context(), dir, listen, peers) })
	start.Flags().StringVar(&listen, "listen", "127.0.0.1:8101", "loopback host:port")
	start.Flags().StringVar(&dir, "data", "data/a", "node database directory")
	start.Flags().StringSliceVar(&peers, "peer", nil, "neighbor host:port (repeatable)")
	nodes.AddCommand(start)
	nodes.AddCommand(command("peers", "Show configured peers, sync times and download counts", cobra.NoArgs, func(c *cobra.Command, _ []string) error {
		client, err := node.Dial(cfg.node)
		if err != nil {
			return err
		}
		v, err := client.Peers(c.Context())
		if err != nil {
			return err
		}
		return output(c, v)
	}))
	wallets := group("wallet", "Manage local wallets")
	wallets.AddCommand(command("new", "Create a signing key and print its address", cobra.NoArgs, func(c *cobra.Command, _ []string) error {
		a, err := wallet.Create(cfg.wallets)
		if err == nil {
			fmt.Fprintln(c.OutOrStdout(), a)
		}
		return err
	}))
	var outputs bool
	balance := command("balance ADDRESS", "Show confirmed and spendable balances", cobra.ExactArgs(1), func(c *cobra.Command, args []string) error {
		client, err := node.Dial(cfg.node)
		if err != nil {
			return err
		}
		if outputs {
			f, err := client.Funds(c.Context(), args[0])
			if err != nil {
				return err
			}
			return output(c, f)
		}
		v, err := client.Balance(c.Context(), args[0])
		if err != nil {
			return err
		}
		return output(c, v)
	})
	balance.Flags().BoolVar(&outputs, "utxos", false, "include all spendable outputs using paged requests")
	wallets.AddCommand(balance)
	txs := group("tx", "Transfer and inspect coins")
	var fee int64
	send := command("send FROM TO AMOUNT", "Sign locally and submit a payment", cobra.ExactArgs(3), func(c *cobra.Command, args []string) error {
		amount, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return fmt.Errorf("amount: %w", err)
		}
		client, err := node.Dial(cfg.node)
		if err != nil {
			return err
		}
		id, err := client.Send(c.Context(), cfg.wallets, args[0], args[1], amount, fee)
		if err == nil {
			fmt.Fprintln(c.OutOrStdout(), id)
		}
		return err
	})
	send.Flags().Int64Var(&fee, "fee", 1, "transaction fee in integer units")
	txs.AddCommand(send)
	txs.AddCommand(command("status TXID", "Show pending, confirmed or side-branch status", cobra.ExactArgs(1), func(c *cobra.Command, args []string) error {
		var id ledger.Hash
		if err := id.UnmarshalText([]byte(args[0])); err != nil {
			return err
		}
		client, err := node.Dial(cfg.node)
		if err != nil {
			return err
		}
		v, err := client.TxStatus(c.Context(), id)
		if err != nil {
			return err
		}
		return output(c, v)
	}))
	chain := group("chain", "Inspect the active chain")
	chain.AddCommand(command("status", "Show tip, height, pool and miner status", cobra.NoArgs, func(c *cobra.Command, _ []string) error {
		client, err := node.Dial(cfg.node)
		if err != nil {
			return err
		}
		v, err := client.Status(c.Context())
		if err != nil {
			return err
		}
		return output(c, v)
	}))
	block := group("block", "Inspect candidate blocks")
	block.AddCommand(cfg.minerCommand(true), cfg.compareCommand())
	root.AddCommand(nodes, wallets, txs, chain, block, cfg.minerCommand(false))
}

// Share the policy and capacity flags so a preview uses the same selection rules as
// mining. Each request takes its own pool snapshot.
//
// 预览与挖矿共用策略和容量参数，保证选取规则一致。每次请求都会重新获取交易池快照。
func (cfg *settings) minerCommand(preview bool) *cobra.Command {
	use, help := "mine ADDRESS", "Start one round of background mining"
	if preview {
		use, help = "preview ADDRESS", "Preview candidate transactions, fees and serialized size"
	}
	var q node.MineRequest
	cmd := command(use, help, cobra.ExactArgs(1), func(c *cobra.Command, args []string) error {
		client, err := node.Dial(cfg.node)
		if err != nil {
			return err
		}
		q.Address = args[0]
		q.Policy = strings.ToLower(q.Policy)
		if preview {
			v, err := client.Preview(c.Context(), q)
			if err != nil {
				return err
			}
			return output(c, v)
		}
		if err = client.Mine(c.Context(), q); err != nil {
			return err
		}
		fmt.Fprintln(c.OutOrStdout(), "mining started")
		return nil
	})
	cmd.Flags().StringVar(&q.Policy, "policy", "cluster", "cluster or ancestor")
	cmd.Flags().IntVar(&q.Capacity, "capacity", ledger.MaxBlockBytes, "maximum encoded block size in bytes")
	return cmd
}
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := rootCommand().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
