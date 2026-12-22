// Command router-matter is the router-side daemon: it collects router state,
// runs filters/actions and serves the web panel and the Matter bridge API.
package main

import (
	"flag"
	"fmt"
	"os"

	"router-matter/internal/app"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "action":
			if len(os.Args) < 3 {
				fmt.Fprintln(os.Stderr, "usage: router-matter action <id> [-config path]")
				os.Exit(2)
			}
			os.Exit(run(func(path string) error { return app.ActionCLI(path, os.Args[2]) }))
		case "state":
			topic := ""
			if len(os.Args) > 2 {
				topic = os.Args[2]
			}
			os.Exit(run(func(path string) error { return app.StateCLI(path, topic) }))
		case "config":
			if len(os.Args) < 3 || os.Args[2] != "validate" {
				fmt.Fprintln(os.Stderr, "usage: router-matter config validate [-config path]")
				os.Exit(2)
			}
			os.Exit(run(app.ValidateCLI))
		case "password":
			newPassword := ""
			if len(os.Args) > 2 {
				newPassword = os.Args[2]
			}
			os.Exit(run(func(path string) error { return app.PasswordCLI(path, newPassword) }))
		case "version", "--version", "-v":
			fmt.Println("router-matter", app.Version)
			return
		case "help", "--help", "-h":
			usage()
			return
		case "run":
			os.Exit(run(func(path string) error { return app.Run(app.Options{ConfigPath: path}) }))
		default:
			fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
			usage()
			os.Exit(2)
		}
		return
	}
	if err := app.Run(app.Options{ConfigPath: configPath(os.Args[1:])}); err != nil {
		fmt.Fprintln(os.Stderr, "router-matter:", err)
		os.Exit(1)
	}
}

// run parses the trailing flags of a subcommand and calls fn.
func run(fn func(configPath string) error) int {
	path := configPath(os.Args[2:])
	if err := fn(path); err != nil {
		fmt.Fprintln(os.Stderr, "router-matter:", err)
		return 1
	}
	return 0
}

// configPath extracts -config from args, falling back to the default location.
func configPath(args []string) string {
	path := os.Getenv("RM_CONFIG")
	fs := flag.NewFlagSet("router-matter", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&path, "config", path, "path to config.json")
	fs.StringVar(&path, "c", path, "path to config.json (shorthand)")
	_ = fs.Parse(args)
	if path == "" {
		path = "config/config.json"
	}
	return path
}

func usage() {
	fmt.Fprint(os.Stderr, `router-matter — мост между роутером и Matter

Использование:
  router-matter [run] [-config config/config.json]   запустить демон
  router-matter action <id> [-config path]           выполнить действие из конфига
  router-matter state [topic] [-config path]         опросить роутер и вывести состояние
  router-matter config validate [-config path]       проверить конфигурацию
  router-matter password [new] [-config path]        задать/сгенерировать пароль админа
  router-matter version                              версия

Панель управления по умолчанию: http://<router>:8787
Matter bridge (sidecar): ./matter-sidecar, control port 8790
`)
}
