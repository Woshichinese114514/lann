package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"time"

	"lann/internal/notifier"
)

func setupWindowsAppID() int {
	if runtime.GOOS != "windows" {
		fmt.Printf("setup windows-appid: nothing to do on %s (only Windows needs an AppID)\n", runtime.GOOS)
		return exitOK
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	runner := notifier.ExecRunner{Timeout: 10 * time.Second}
	err := runner.Run(ctx, notifier.RunOpts{
		Name: "reg.exe",
		Args: []string{"add", "HKCU\\Software\\Classes\\AppUserModelId\\Lann.Notify", "/v", "DisplayName", "/d", "lann", "/f"},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "setup:", err)
		return exitTransport
	}
	fmt.Println("registered AppUserModelId Lann.Notify under HKCU")
	return exitOK
}
