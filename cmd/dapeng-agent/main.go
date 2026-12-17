// dapeng-agent 是企业内部 AI 智能体平台的入口。
//
//	dapeng-agent serve                          启动 Web 服务（默认）
//	dapeng-agent ingest <目录>                   把目录下的 .md/.txt 导入知识库
//	dapeng-agent eval [-set default] [-versions v1,v2] [-min-pass 0.8] [-out report.md]
//	dapeng-agent retrieval [-set default] [-k 3]  对比三种检索策略
//	dapeng-agent workflow <id> key=value ...    运行一个工作流
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/app"
	"github.com/wangzhipen/Dapeng-Agent/internal/eval"
	"github.com/wangzhipen/Dapeng-Agent/internal/server"
	"github.com/wangzhipen/Dapeng-Agent/web"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	cmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch cmd {
	case "serve":
		err = serve(ctx)
	case "ingest":
		err = ingest(ctx, args)
	case "eval":
		err = runEval(ctx, args)
	case "retrieval":
		err = runRetrieval(ctx, args)
	case "workflow":
		err = runWorkflow(ctx, args)
	case "help", "-h", "--help":
		fmt.Println("用法: dapeng-agent [serve|ingest <目录>|eval|retrieval|workflow <id> k=v...]")
	default:
		err = fmt.Errorf("未知命令 %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context) error {
	cfg := app.FromEnv()
	a, err := app.New(ctx, cfg)
	if err != nil {
		return err
	}
	defer a.Close()
	if err := a.SeedKnowledge(ctx); err != nil {
		slog.Warn("导入示例知识库失败", "err", err)
	}
	host, _, _ := net.SplitHostPort(cfg.Addr)
	if cfg.AuthToken == "" && host != "127.0.0.1" && host != "localhost" {
		slog.Warn("服务监听在非本机地址且未设置 AUTH_TOKEN，任何能访问端口的人都可以使用，请在生产环境设置 AUTH_TOKEN")
	}
	a.Scheduler.Start(ctx)
	srv := &http.Server{Addr: cfg.Addr, Handler: (&server.Server{App: a, Static: web.Dist()}).Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	slog.Info("Dapeng-Agent 已启动", "addr", "http://"+cfg.Addr, "model", a.Model.Name(), "kb", a.KB.Info(), "connectors", a.Connectors)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// offline 为命令行模式组装应用：内置模拟业务系统在一个临时端口上提供服务，让连接器可用。
func offline(ctx context.Context) (*app.App, func(), error) {
	cfg := app.FromEnv()
	var ln net.Listener
	if cfg.MockBiz {
		var err error
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, nil, err
		}
		cfg.PublicURL = "http://" + ln.Addr().String()
	}
	a, err := app.New(ctx, cfg)
	if err != nil {
		if ln != nil {
			ln.Close()
		}
		return nil, nil, err
	}
	if err := a.SeedKnowledge(ctx); err != nil {
		return nil, nil, err
	}
	var srv *http.Server
	if ln != nil {
		srv = &http.Server{Handler: a.Biz.Handler(), ReadHeaderTimeout: 5 * time.Second}
		go srv.Serve(ln)
	}
	return a, func() {
		if srv != nil {
			srv.Close()
		}
		a.Close()
	}, nil
}

func ingest(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("用法: dapeng-agent ingest <目录>")
	}
	a, done, err := offline(ctx)
	if err != nil {
		return err
	}
	defer done()
	docs, err := a.KB.IngestDir(ctx, args[0])
	if err != nil {
		return err
	}
	for _, d := range docs {
		fmt.Printf("%-40s %3d 块  %s\n", d.Source, d.Chunks, d.Title)
	}
	fmt.Println("知识库:", a.KB.Info())
	return nil
}

func runEval(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("eval", flag.ExitOnError)
	set := fs.String("set", "default", "评测集名称（evals/<名称>.yaml）")
	versions := fs.String("versions", "", "要对比的提示词版本，逗号分隔；空表示生效版本")
	minPass := fs.Float64("min-pass", 0, "最后一个版本的通过率低于该值时退出码为 1（用于 CI 质量门禁）")
	out := fs.String("out", "", "把 Markdown 报告写入文件")
	jsonOut := fs.String("json", "", "把详细结果写入 JSON 文件")
	fs.Parse(args)
	a, done, err := offline(ctx)
	if err != nil {
		return err
	}
	defer done()
	cases, err := eval.LoadCases(a.Path("evals", *set+".yaml"))
	if err != nil {
		return err
	}
	vs := []string{""}
	if *versions != "" {
		vs = strings.Split(*versions, ",")
	}
	var sums []eval.Summary
	for _, v := range vs {
		s := eval.Run(ctx, a.Agent, cases, strings.TrimSpace(v))
		sums = append(sums, s)
		for _, r := range s.Results {
			mark := "✓"
			if !r.Pass {
				mark = "✗"
			}
			fmt.Printf("[%s] %s %-28s score=%.2f %v\n", s.PromptVersion, mark, r.ID, r.Score, r.Checks)
			if r.Error != "" {
				fmt.Printf("      错误：%s\n", r.Error)
			}
		}
	}
	report := fmt.Sprintf("# 评测报告\n\n- 模型：%s\n- 评测集：%s（%d 条）\n- 时间：%s\n\n%s", a.Model.Name(), *set, len(cases), time.Now().In(a.Loc).Format("2006-01-02 15:04"), eval.Compare(sums))
	fmt.Println()
	fmt.Println(report)
	if *out != "" {
		if err := os.WriteFile(*out, []byte(report), 0o644); err != nil {
			return err
		}
	}
	if *jsonOut != "" {
		b, _ := json.MarshalIndent(sums, "", "  ")
		if err := os.WriteFile(*jsonOut, b, 0o644); err != nil {
			return err
		}
	}
	last := sums[len(sums)-1]
	if *minPass > 0 && last.PassRate < *minPass {
		return fmt.Errorf("质量门禁未通过：%s 通过率 %.0f%% 低于 %.0f%%", last.PromptVersion, last.PassRate*100, *minPass*100)
	}
	return nil
}

func runRetrieval(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("retrieval", flag.ExitOnError)
	set := fs.String("set", "default", "评测集名称")
	k := fs.Int("k", 3, "Top K")
	fs.Parse(args)
	a, done, err := offline(ctx)
	if err != nil {
		return err
	}
	defer done()
	cases, err := eval.LoadCases(a.Path("evals", *set+".yaml"))
	if err != nil {
		return err
	}
	res, err := eval.Retrieval(ctx, a.KB, cases, *k)
	if err != nil {
		return err
	}
	fmt.Printf("| 检索策略 | Recall@%d | MRR |\n|---|---|---|\n", *k)
	for _, r := range res {
		fmt.Printf("| %s | %.0f%% | %.3f |\n", r.Mode, r.Recall*100, r.MRR)
	}
	return nil
}

func runWorkflow(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New("用法: dapeng-agent workflow <id> key=value ...")
	}
	a, done, err := offline(ctx)
	if err != nil {
		return err
	}
	defer done()
	inputs := map[string]string{}
	for _, kv := range args[1:] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("参数 %q 应为 key=value", kv)
		}
		inputs[k] = v
	}
	run, err := a.Workflows.Start(ctx, args[0], inputs, "manual")
	if err != nil {
		return err
	}
	// 命令行没有审批界面：打印每一步的状态和最终输出，遇到审批节点时停止
	for _, st := range run.Steps {
		fmt.Printf("%-14s %-8s %-18s %dms\n", st.ID, st.Type, st.Status, st.DurationMS)
	}
	fmt.Println("\n状态：", run.Status)
	if run.Output != nil {
		if s, ok := run.Output.(string); ok {
			fmt.Println(s)
		} else {
			b, _ := json.MarshalIndent(run.Output, "", "  ")
			fmt.Println(string(b))
		}
	}
	if run.Status == "waiting_approval" {
		fmt.Fprintln(os.Stderr, "\n工作流在等待审批："+run.Approval+"\n请在 Web 界面的「工作流」页审批。")
	}
	return nil
}
