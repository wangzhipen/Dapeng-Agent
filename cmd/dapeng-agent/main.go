// dapeng-agent 是企业内部 AI 智能体平台的入口。
//
//	dapeng-agent serve                          启动 Web 服务（默认）
//	dapeng-agent ingest [-workspace id] <目录>   把目录下的 Word / PDF / Markdown / TXT / HTML 导入知识库
//	dapeng-agent user create <邮箱> [-name 名字] [-super] [-workspace id -role member]
//	dapeng-agent user reset-password <邮箱>      忘记密码时重置（生成临时密码，登录后必须修改）
//	dapeng-agent user list
//	dapeng-agent eval [-set default] [-versions v1,v2] [-min-pass 0.8] [-out report.md]
//	dapeng-agent retrieval [-set default] [-k 3]  对比三种检索策略
//	dapeng-agent workflow <id> key=value ...    运行一个工作流
//	dapeng-agent gen-key                        生成 SECRET_KEY（加密界面里保存的 API Key 和令牌）
//	dapeng-agent migrate [-status]              执行（或查看）数据库迁移
//	dapeng-agent backup [-out 文件|-dir 目录]    备份数据库里的全部业务数据
//	dapeng-agent restore -in 文件 -yes           用备份覆盖数据库（先停服务）
//	dapeng-agent prune                          按 RETENTION_DAYS / AUDIT_RETENTION_DAYS 清理过期数据
//	dapeng-agent version                        显示版本
package main

import (
	"context"
	"crypto/rand"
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
	"github.com/wangzhipen/Dapeng-Agent/internal/audit"
	"github.com/wangzhipen/Dapeng-Agent/internal/auth"
	"github.com/wangzhipen/Dapeng-Agent/internal/eval"
	"github.com/wangzhipen/Dapeng-Agent/internal/secret"
	"github.com/wangzhipen/Dapeng-Agent/internal/server"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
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
	case "user":
		err = runUser(ctx, args)
	case "gen-key":
		fmt.Println(secret.NewKey())
	case "migrate":
		err = runMigrate(ctx, args)
	case "backup":
		err = runBackup(ctx, args)
	case "restore":
		err = runRestore(ctx, args)
	case "prune":
		err = runPrune(ctx)
	case "version", "-v", "--version":
		fmt.Println(app.Version)
	case "help", "-h", "--help":
		fmt.Println("用法: dapeng-agent [serve|ingest [-workspace id] <目录>|eval|retrieval|workflow [-workspace id] <id> k=v...|user create|reset-password|list|gen-key|migrate|backup|restore|prune|version]")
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
	if cfg.SeedSamples {
		if err := a.SeedKnowledge(ctx); err != nil {
			slog.Warn("导入示例知识库失败", "err", err)
		}
	}
	if !cfg.SecureCookie && strings.HasPrefix(cfg.PublicURL, "https://") {
		slog.Warn("PUBLIC_URL 是 https，建议设置 COOKIE_SECURE=true，让登录 Cookie 只走 HTTPS")
	}
	a.Scheduler.Start(ctx)
	a.StartMaintenance(ctx)
	a.ResumeWorkflows(ctx)
	srv := &http.Server{Addr: cfg.Addr, Handler: (&server.Server{App: a, Static: web.Dist()}).Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	slog.Info("Dapeng-Agent 已启动", "version", app.Version, "addr", "http://"+cfg.Addr, "model", a.Model.Name(), "kb", a.KB.Info(), "connectors", a.Connectors())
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
	fs := flag.NewFlagSet("ingest", flag.ExitOnError)
	ws := fs.String("workspace", auth.DefaultWorkspace, "导入到哪个工作空间")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return errors.New("用法: dapeng-agent ingest [-workspace id] <目录>")
	}
	a, done, err := offline(ctx)
	if err != nil {
		return err
	}
	defer done()
	rt, err := a.Runtime(ctx, *ws)
	if err != nil {
		return err
	}
	docs, err := rt.KB.IngestDir(ctx, fs.Arg(0))
	if err != nil {
		return err
	}
	for _, d := range docs {
		fmt.Printf("%-40s %3d 块  %s\n", d.Source, d.Chunks, d.Title)
	}
	fmt.Println("知识库:", rt.KB.Info())
	a.Audit.Write(ctx, audit.Entry{Workspace: *ws, ActorID: "cli", Actor: "命令行", Action: "kb.import_dir", Target: fs.Arg(0), Detail: fmt.Sprintf("%d 篇文档", len(docs))})
	return nil
}

func runEval(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("eval", flag.ExitOnError)
	set := fs.String("set", "default", "评测集名称（evals/<名称>.yaml）")
	versions := fs.String("versions", "", "要对比的提示词版本，逗号分隔；空表示生效版本")
	minPass := fs.Float64("min-pass", 0, "最后一个版本的通过率低于该值时退出码为 1（用于 CI 质量门禁）")
	out := fs.String("out", "", "把 Markdown 报告写入文件")
	jsonOut := fs.String("json", "", "把详细结果写入 JSON 文件")
	note := fs.String("note", "", "实验备注，会和结果一起保存在实验记录里")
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
			} else if !r.Pass {
				// 没通过的用例把调用的工具和回答开头打出来，方便直接在日志里排查原因
				fmt.Printf("      工具：%v\n", r.Tools)
				fmt.Printf("      回答：%s\n", oneLine(r.Answer, 300))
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
	e := eval.NewExperiment(eval.KindPrompt, *set, "cli", a.Model.Name(), *note)
	e.Embedder, e.Prompt, e.Prompts = a.Embedder.Name(), "assistant", sums
	e.Finish()
	_ = eval.History{Col: store.Of(a.Store, "experiment", auth.DefaultWorkspace), Keep: 200}.Save(ctx, e)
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
	modes := fs.String("configs", "vector,keyword,hybrid,hybrid+local", "要对比的检索方式，逗号分隔，重排写在 + 后面（local / llm / api）")
	chunking := fs.Bool("chunking", false, "同时对比切分策略（heading / sentence / fixed / 小块）")
	note := fs.String("note", "", "实验备注")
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
	var configs []eval.RetrievalConfig
	for _, m := range strings.Split(*modes, ",") {
		mode, rerank, _ := strings.Cut(strings.TrimSpace(m), "+")
		configs = append(configs, eval.RetrievalConfig{Mode: mode, Rerank: rerank})
	}
	res, err := eval.Retrieval(ctx, a.KB, cases, *k, configs)
	if err != nil {
		return err
	}
	hist := eval.History{Col: store.Of(a.Store, "experiment", auth.DefaultWorkspace), Keep: 200}
	e := eval.NewExperiment(eval.KindRetrieval, *set, "cli", a.Model.Name(), *note)
	e.Embedder, e.Retrieval = a.Embedder.Name(), res
	e.Finish()
	_ = hist.Save(ctx, e)
	fmt.Printf("| 检索方式 | Recall@%d | Hit@1 | MRR | 原文命中 | 平均耗时 |\n|---|---|---|---|---|---|\n", *k)
	for _, r := range res {
		fmt.Printf("| %s | %.0f%% | %.0f%% | %.3f | %s | %.1f ms |\n", r.Label, r.Recall*100, r.Hit1*100, r.MRR, evidence(r), r.AvgLatencyMS)
		if r.Error != "" {
			fmt.Println("  ", r.Error)
		}
	}
	if *chunking {
		cr, err := eval.Chunking(ctx, a.KB, cases, *k, eval.RetrievalConfig{Mode: "hybrid"}, nil)
		if err != nil {
			return err
		}
		e := eval.NewExperiment(eval.KindChunking, *set, "cli", a.Model.Name(), *note)
		e.Embedder, e.Chunking = a.Embedder.Name(), cr
		e.Finish()
		_ = hist.Save(ctx, e)
		fmt.Printf("\n| 切分配置 | 块数 | 平均字数 | Recall@%d | Hit@1 | MRR | 原文命中 |\n|---|---|---|---|---|---|---|\n", *k)
		for _, r := range cr {
			fmt.Printf("| %s | %d | %.0f | %.0f%% | %.0f%% | %.3f | %s |\n", r.Label, r.Chunks, r.AvgRunes, r.Recall*100, r.Hit1*100, r.MRR, evidence(r.RetrievalResult))
		}
	}
	return nil
}

func evidence(r eval.RetrievalResult) string {
	if r.EvidenceCases == 0 {
		return "-"
	}
	return fmt.Sprintf("%.0f%%", r.Evidence*100)
}

func runWorkflow(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("workflow", flag.ExitOnError)
	ws := fs.String("workspace", auth.DefaultWorkspace, "在哪个工作空间运行")
	fs.Parse(args)
	args = fs.Args()
	if len(args) < 1 {
		return errors.New("用法: dapeng-agent workflow [-workspace id] <id> key=value ...")
	}
	a, done, err := offline(ctx)
	if err != nil {
		return err
	}
	defer done()
	rt, err := a.Runtime(ctx, *ws)
	if err != nil {
		return err
	}
	inputs := map[string]string{}
	for _, kv := range args[1:] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("参数 %q 应为 key=value", kv)
		}
		inputs[k] = v
	}
	run, err := rt.Workflows.Start(ctx, args[0], inputs, "cli")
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

// runUser 是账号运维命令：直接操作数据库，不经过 Web 接口（用于忘记管理员密码等情况）。
func runUser(ctx context.Context, args []string) error {
	usage := errors.New("用法: dapeng-agent user create <邮箱> [-name 名字] [-super] [-workspace id] [-role admin|member|viewer]\n      dapeng-agent user reset-password <邮箱>\n      dapeng-agent user list")
	if len(args) < 1 {
		return usage
	}
	sub, args := args[0], args[1:]
	a, err := app.New(ctx, app.FromEnv())
	if err != nil {
		return err
	}
	defer a.Close()
	cli := audit.Entry{ActorID: "cli", Actor: "命令行"}
	switch sub {
	case "list":
		for _, u := range a.Auth.Users() {
			flags := ""
			if u.SuperAdmin {
				flags += " 平台管理员"
			}
			if u.Disabled {
				flags += " 已停用"
			}
			fmt.Printf("%-32s %-12s%s\n", u.Email, u.Name, flags)
		}
		return nil
	case "create":
		fs := flag.NewFlagSet("user create", flag.ExitOnError)
		name := fs.String("name", "", "显示名")
		super := fs.Bool("super", false, "设为平台管理员")
		ws := fs.String("workspace", "", "同时加入这个工作空间")
		role := fs.String("role", "member", "在空间里的角色")
		email, rest := firstArg(args)
		fs.Parse(rest)
		if email == "" {
			return usage
		}
		pw := randomPassword()
		u, err := a.Auth.CreateUser(ctx, email, *name, pw, *super)
		if err != nil {
			return err
		}
		if err := a.Auth.RequirePasswordChange(ctx, u.ID); err != nil {
			return err
		}
		if *ws != "" {
			if err := a.Auth.SetMember(ctx, *ws, u.ID, auth.Role(*role)); err != nil {
				return err
			}
		}
		cli.Action, cli.Target = "user.create", u.Email
		a.Audit.Write(ctx, cli)
		fmt.Printf("已创建 %s，临时密码：%s\n首次登录后需要修改密码。\n", u.Email, pw)
		return nil
	case "reset-password":
		email, _ := firstArg(args)
		u, ok := a.Auth.UserByEmail(email)
		if !ok {
			return fmt.Errorf("没有邮箱为 %q 的账号", email)
		}
		pw := randomPassword()
		if _, err := a.Auth.UpdateUser(ctx, u.ID, auth.UserPatch{Password: &pw}); err != nil {
			return err
		}
		cli.Action, cli.Target = "user.reset_password", u.Email
		a.Audit.Write(ctx, cli)
		fmt.Printf("已重置 %s 的密码，临时密码：%s\n该账号原有的登录已全部失效，登录后需要修改密码。\n", u.Email, pw)
		if u.Disabled {
			fmt.Println("注意：这个账号目前是停用状态，需要平台管理员在「用户管理」里启用后才能登录。")
		}
		return nil
	}
	return usage
}

func firstArg(args []string) (string, []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "", args
	}
	return args[0], args[1:]
}

func randomPassword() string {
	const letters = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ"
	const digits = "23456789"
	b := make([]byte, 14)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	out := make([]byte, len(b))
	for i, x := range b {
		if i%4 == 3 {
			out[i] = digits[int(x)%len(digits)]
		} else {
			out[i] = letters[int(x)%len(letters)]
		}
	}
	return string(out)
}

// oneLine 把回答压成一行并截断到 n 个字，用于命令行输出。
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
