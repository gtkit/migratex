package make

import (
	"github.com/gtkit/migratex/console"
	"github.com/spf13/cobra"
)

func newCMDCommand(base Config) *cobra.Command {
	return &cobra.Command{
		Use:   "cmd",
		Short: "Create a command, should be snake_case, example: make cmd backup_database",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runMakeCMD(cmd, args, base)
		},
	}
}

func runMakeCMD(cmd *cobra.Command, args []string, base Config) error {
	cfg := resolveConfig(cmd, base)
	if err := requireModulePath(cfg); err != nil {
		return err
	}
	model := enrichModel(cfg, makeModelFromString(cfg.ProjectName, "cmd", args[0], ""))

	if err := createFileFromStub(cmdFilePath(cfg, model), "cmd", model, writeFailIfExists); err != nil {
		return err
	}

	console.Success("command name: " + model.PackageName)
	console.Success("command variable name: cmd.Cmd" + model.StructName)
	console.Warning("register it on your root command via AddCommand(cmd.Cmd" + model.StructName + ")")
	return nil
}
