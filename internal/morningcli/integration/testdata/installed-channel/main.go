// Package main runs the existing synthetic Channel source as an installed command.
package main

import (
	"context"
	jsonv1 "encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/vibeidle/morning/internal/morningcli/integration/testsource"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "literal $HOME; echo never" || os.Getenv("EXAMPLE_LICENSE") != "secret-value" || os.Getenv("MORNING_INSTALLED_CHANNELS") != "" || os.Getenv("EXAMPLE_EMPTY") != "" {
		fmt.Fprintln(os.Stderr, `{"code":"example.environment","message":"Incorrect command environment."}`)
		os.Exit(2)
	}
	if err := os.WriteFile("child.pid", []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		panic(err)
	}
	fmt.Fprintln(os.Stdout, "secret-value")
	fmt.Fprintln(os.Stderr, "fixture started with license="+os.Getenv("EXAMPLE_LICENSE"))
	// Exercise the default JSON escaping used by ordinary Go commands.
	if err := jsonv1.NewEncoder(os.Stderr).Encode(map[string]string{"level": "error", "message": os.Getenv("EXAMPLE_JSON_SECRET"), "component": "fixture"}); err != nil {
		panic(err)
	}
	mode := os.Getenv("EXAMPLE_MODE")
	if mode == "diagnostic" {
		fmt.Fprintln(os.Stderr, `{"code":"example.already_running","message":"Another instance is running."}`)
		os.Exit(7)
	}
	if mode == "secret-diagnostic" {
		fmt.Fprintln(os.Stderr, `{"code":"example.failed","message":"secret-value"}`)
		os.Exit(7)
	}
	account := os.Getenv("MORNING_CHANNEL_ACCOUNT_ID")
	service, err := channel.New(channel.Config{MorningURL: os.Getenv("MORNING_CHANNEL_ADDRESS"), Info: channelmodel.Info{ChannelType: os.Getenv("MORNING_CHANNEL_TYPE"), AccountID: account, DisplayName: "Installed example"}})
	if err != nil {
		panic(err)
	}
	source := testsource.New()
	if err := source.Register(service); err != nil {
		panic(err)
	}
	if err := service.Run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, `{"code":"example.disconnected","message":"Parent connection closed."}`)
	}
}
