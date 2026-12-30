// dbslim writes a smaller copy of a stopped node's database. It keeps every block, transaction and log, and
// drops the account state that no recent block refers to. See CLI.md.
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/klever-io/klever-go/core"
	hashingFactory "github.com/klever-io/klever-go/crypto/hashing/factory"
	marshalFactory "github.com/klever-io/klever-go/tools/marshal/factory"
	"github.com/spf13/cobra"
)

var appVersion = core.UnVersionedAppString

func main() {
	err := newRootCmd().Execute()
	if err != nil {
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	s := &slimmer{}
	cmd := &cobra.Command{
		Use:          "dbslim",
		Short:        "Write a smaller copy of a stopped node's database, with the full block history",
		Version:      appVersion,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var err error
			// the ones in config/node/config.yaml
			s.marshalizer, err = marshalFactory.NewMarshalizer(marshalFactory.ProtoMarshalizer)
			if err != nil {
				return err
			}
			s.hasher, err = hashingFactory.NewHasher("blake2b")
			if err != nil {
				return err
			}

			start := time.Now()
			s.logf = func(format string, args ...interface{}) {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "[%6.1fs] %s\n", time.Since(start).Seconds(), fmt.Sprintf(format, args...))
			}

			err = s.run()
			if err != nil {
				return err
			}
			s.logf("done: %s", s.output)

			return nil
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&s.source, "source", "", "database directory of the stopped node, the one that holds Static (example: /etc/db/node2/db/108)")
	flags.StringVar(&s.output, "output", "", "directory to create for the smaller copy")
	flags.IntVar(&s.keepRoots, "keep-blocks", 100, "how many recent blocks to keep the account state of")
	flags.Uint64Var(&s.keepMetrics, "keep-metrics", 10000, "how many recent blocks to keep the status metrics of")
	_ = cmd.MarkFlagRequired("source")
	_ = cmd.MarkFlagRequired("output")

	return cmd
}
