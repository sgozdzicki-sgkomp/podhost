package main

import (
	"flag"
	"fmt"
	"os"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "version", "--version", "-v":
		fmt.Println("podhostctl", version)
	case "shell":
		if err := shell(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "podhostctl:", err)
			os.Exit(1)
		}
	case "help", "--help", "-h":
		usage()
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `Usage:
  podhostctl version
  podhostctl shell --server https://panel.example --user ACCOUNT CONTAINER

The shell command prompts for the account password and does not save it.`)
	fmt.Fprintln(os.Stderr, "Licensed under GNU GPL version 3 or later; no warranty. See https://www.gnu.org/licenses/gpl-3.0.txt")
	os.Exit(2)
}

func shell(args []string) error {
	flags := flag.NewFlagSet("shell", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	server := flags.String("server", "", "HTTPS URL of the Podhost panel")
	user := flags.String("user", "", "Podhost account name")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *server == "" || *user == "" || flags.NArg() != 1 {
		return fmt.Errorf("provide --server, --user, and one container name")
	}
	return runShell(*server, *user, flags.Arg(0))
}
