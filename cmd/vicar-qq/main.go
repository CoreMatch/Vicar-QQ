package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/CoreMatch/Vicar-Armorial/community"
	"github.com/CoreMatch/Vicar-QQ/qq"
	"github.com/CoreMatch/Vicar/bridge"
	"github.com/CoreMatch/Vicar/bridgeapi"
)

func run(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: vicar-qq <config.json>")
	}
	var config bridge.Config
	var extensions struct {
		community.Config
		PortalChat struct {
			URL          string   `json:"url"`
			Destinations []string `json:"destinations"`
		} `json:"portalChat"`
		QQ struct {
			AppIDEnv     string `json:"appIdEnv"`
			AppSecretEnv string `json:"appSecretEnv"`
		} `json:"qq"`
	}
	if err := bridge.LoadConfig(args[0], &config, &extensions); err != nil {
		return err
	}
	appID, err := bridgeapi.Env(extensions.QQ.AppIDEnv)
	if err != nil {
		return err
	}
	appSecret, err := bridgeapi.Env(extensions.QQ.AppSecretEnv)
	if err != nil {
		return err
	}
	register, err := extensions.Config.Register(config)
	if err != nil {
		return err
	}
	if len(extensions.PortalChat.Destinations) > 0 {
		endpoint, err := bridgeapi.ServiceURL(extensions.PortalChat.URL, false)
		if err != nil {
			return errors.New("invalid Portal Chat URL")
		}
		portalRoutes := make(map[string]string)
		for _, destination := range extensions.PortalChat.Destinations {
			if _, ok := config.Groups[destination]; !ok {
				return errors.New("unknown Portal Chat destination " + destination)
			}
			portalRoutes[destination] = endpoint
		}
		register = withPortalChat(register, portalRoutes)
	}
	return bridge.Serve(ctx, config, qq.New(appID, appSecret), register)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		slog.Error("QQ bridge stopped", "error", err)
		os.Exit(1)
	}
}
