package main

// commands lists every subcommand. A new subcommand lives in its own file
// (for example serve.go exporting serveCommand) and is registered by adding
// one line to the slice below.
func commands() []command {
	return []command{
		migrateCommand,
		importUSDACommand,
		serveCommand,
		backupCommand,
		usdaExtractCommand,
	}
}
