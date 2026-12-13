package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/winstonfly/tidyfs-driver-115/internal/driver115"
	"github.com/winstonfly/tidyfs-driver-115/internal/tsp"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "login":
			runLogin(os.Args[2:])
			return
		case "status":
			runStatus(os.Args[2:])
			return
		case "-h", "--help", "help":
			printUsage()
			return
		}
	}

	// Default mode: TSP v1 JSON-RPC 2.0 over stdio (invoked by tidyfs host)
	if err := tsp.ServeStdio(driver115.New()); err != nil {
		fmt.Fprintf(os.Stderr, "tidyfs-driver-115 fatal: %v\n", err)
		os.Exit(1)
	}
}

func runLogin(args []string) {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	appType := fs.String("app", "alipaymini", "115 login client type: alipaymini (default, avoids tv/web/mobile conflict), wechatmini, harmony, tv, web")
	sessionPath := fs.String("session", "", "Custom session file path (default ~/.tidyfs/115-session.json)")
	_ = fs.Parse(args)

	sess, err := driver115.LoginWithQRCode(*appType, *sessionPath, os.Stdout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "登录失败: %v\n", err)
		os.Exit(1)
	}

	savedPath := *sessionPath
	if savedPath == "" {
		savedPath, _ = driver115.DefaultSessionPath()
	}
	fmt.Printf("\n✓ 115 登录成功！账号: %s (uid=%s)\n", sess.UserName, sess.UserID)
	fmt.Printf("✓ 会话已加密权限(0600)保存至: %s\n\n", savedPath)
	fmt.Println("在 ~/.tidyfs/config.yaml 中添加以下配置即可直接使用:")
	fmt.Println("remotes:")
	fmt.Println("  my115:")
	fmt.Printf("    driver: %s\n", os.Args[0])
	fmt.Println("    config:")
	fmt.Println("      root_cid: \"0\"   # 可替换为任意 115 测试目录 CID")
	fmt.Println("      qps: 1.5")
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	sessionPath := fs.String("session", "", "Custom session file path (default ~/.tidyfs/115-session.json)")
	_ = fs.Parse(args)

	sess, err := driver115.LoadSession(*sessionPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "未找到本地 115 登录会话: %v\n请先运行: tidyfs-driver-115 login\n", err)
		os.Exit(1)
	}
	info, err := driver115.CheckCookieAuth(sess.Cookie)
	if err != nil {
		fmt.Fprintf(os.Stderr, "会话校验失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("✓ 115 会话有效: %s (app=%s, logged_in=%s)\n", info, sess.App, sess.CreatedAt)
}

func printUsage() {
	fmt.Println("tidyfs-driver-115 — Official Go TSP v1 plugin for 115 Cloud")
	fmt.Println()
	fmt.Println("Usage:")
	fmt.Println("  tidyfs-driver-115                 Start TSP v1 JSON-RPC stdio server (called by tidyfs)")
	fmt.Println("  tidyfs-driver-115 login [--app alipaymini]  Scan QR code with 115 mobile App to login")
	fmt.Println("  tidyfs-driver-115 status            Check saved 115 session status")
}
