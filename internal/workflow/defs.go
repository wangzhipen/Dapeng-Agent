package workflow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// 流程定义的增删改、版本和 Webhook 令牌。
//
// 内置流程来自配置目录下的 YAML，所有空间都能看到，也作为“从模板新建”的模板。
// 空间里保存的流程放在 workflow_def 集合，每次保存的快照放在 workflow_def_version 集合（id@版本号）。
// 保存一个和内置流程同 id 的流程，就是在本空间改写它；删掉改写后恢复成内置版本。

// maxVersions 是每个流程最多保留的历史版本数。
const maxVersions = 50

var (
	ErrBuiltin  = errors.New("内置流程不能删除；可以修改后保存成本空间的版本")
	ErrConflict = errors.New("流程已被别人修改，请刷新后再保存")
	ErrExists   = errors.New("已有同 id 的流程")
)

type hookRecord struct {
	Workflow  string    `json:"workflow"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"createdAt"`
	CreatedBy string    `json:"createdBy"`
}

// AttachStore 让引擎把流程定义、版本和 Webhook 令牌存进本空间，并加载已保存的流程。
func (e *Engine) AttachStore(ctx context.Context, defs, versions, hooks *store.Collection) error {
	saved, err := store.Load[Definition](ctx, defs, 0)
	if err != nil {
		return err
	}
	hs, err := store.Load[hookRecord](ctx, hooks, 0)
	if err != nil {
		return err
	}
	e.dmu.Lock()
	defer e.dmu.Unlock()
	e.defCol, e.verCol, e.hookCol = defs, versions, hooks
	for _, d := range saved {
		if Validate(d) != nil {
			continue
		}
		_, d.Customized = e.builtin[d.ID]
		d.Builtin = false
		e.Defs[d.ID] = d
	}
	e.hooks = map[string]hookRecord{}
	for _, h := range hs {
		e.hooks[h.Workflow] = h
	}
	return nil
}

// Templates 返回内置流程，供“从模板新建”使用。
func (e *Engine) Templates() []Definition {
	e.dmu.RLock()
	defer e.dmu.RUnlock()
	out := make([]Definition, 0, len(e.builtin))
	for _, d := range e.builtin {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Save 保存一个流程（新建或修改），版本号加一并记录快照。baseVersion>0 时检查没有被别人先改过。
func (e *Engine) Save(ctx context.Context, d Definition, by string, baseVersion int, create bool) (Definition, error) {
	d.ID = strings.TrimSpace(d.ID)
	d.Name = strings.TrimSpace(d.Name)
	if d.Name == "" {
		d.Name = d.ID
	}
	if err := Validate(d); err != nil {
		return Definition{}, err
	}
	e.dmu.Lock()
	defer e.dmu.Unlock()
	cur, exists := e.Defs[d.ID]
	if create && exists {
		return Definition{}, fmt.Errorf("%w：%s", ErrExists, d.ID)
	}
	if !create && !exists {
		return Definition{}, ErrNotFound
	}
	if baseVersion > 0 && exists && cur.Version != baseVersion {
		return Definition{}, ErrConflict
	}
	now := time.Now().UTC()
	d.Version = cur.Version + 1
	if d.Version < 1 {
		d.Version = 1
	}
	d.UpdatedAt, d.UpdatedBy = &now, by
	_, d.Customized = e.builtin[d.ID]
	d.Builtin, d.Webhook = false, false
	if err := e.verCol.Put(ctx, versionKey(d.ID, d.Version), d); err != nil {
		return Definition{}, err
	}
	if err := e.defCol.Put(ctx, d.ID, d); err != nil {
		return Definition{}, err
	}
	e.Defs[d.ID] = d
	e.trimVersionsLocked(ctx, d.ID, d.Version)
	return d, nil
}

func versionKey(id string, v int) string { return id + "@" + strconv.Itoa(v) }

func (e *Engine) trimVersionsLocked(ctx context.Context, id string, latest int) {
	if latest <= maxVersions {
		return
	}
	_ = e.verCol.Delete(ctx, versionKey(id, latest-maxVersions))
}

// Delete 删除本空间保存的流程。改写过的内置流程恢复成内置版本，没改过的内置流程不能删。
func (e *Engine) Delete(ctx context.Context, id string) (restoredBuiltin bool, err error) {
	e.dmu.Lock()
	defer e.dmu.Unlock()
	cur, ok := e.Defs[id]
	if !ok {
		return false, ErrNotFound
	}
	if cur.Builtin {
		return false, ErrBuiltin
	}
	if err := e.defCol.Delete(ctx, id); err != nil {
		return false, err
	}
	for v := 1; v <= cur.Version; v++ {
		_ = e.verCol.Delete(ctx, versionKey(id, v))
	}
	if h, ok := e.hooks[id]; ok {
		_ = e.hookCol.Delete(ctx, h.Workflow)
		delete(e.hooks, id)
	}
	if b, ok := e.builtin[id]; ok {
		e.Defs[id] = b
		return true, nil
	}
	delete(e.Defs, id)
	return false, nil
}

// Versions 返回一个流程保存过的版本（新的在前），不含步骤明细。
func (e *Engine) Versions(ctx context.Context, id string) ([]Definition, error) {
	e.dmu.RLock()
	cur, ok := e.Defs[id]
	e.dmu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	var out []Definition
	for v := cur.Version; v >= 1 && v > cur.Version-maxVersions; v-- {
		var d Definition
		if err := e.verCol.Get(ctx, versionKey(id, v), &d); err != nil {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

// Version 返回某个历史版本的完整定义。
func (e *Engine) Version(ctx context.Context, id string, v int) (Definition, error) {
	var d Definition
	if err := e.verCol.Get(ctx, versionKey(id, v), &d); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return Definition{}, fmt.Errorf("版本 %d 不存在", v)
		}
		return Definition{}, err
	}
	return d, nil
}

// Restore 把某个历史版本另存为最新版本。
func (e *Engine) Restore(ctx context.Context, id string, v int, by string) (Definition, error) {
	old, err := e.Version(ctx, id, v)
	if err != nil {
		return Definition{}, err
	}
	old.Note = fmt.Sprintf("恢复到版本 %d", v)
	return e.Save(ctx, old, by, 0, false)
}

// ---- Webhook 令牌 ----

// EnableWebhook 为流程生成新的 Webhook 令牌（旧令牌立即失效），只在这里返回一次明文。
func (e *Engine) EnableWebhook(ctx context.Context, id, by string) (string, error) {
	if _, ok := e.Def(id); !ok {
		return "", ErrNotFound
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := "whk_" + hex.EncodeToString(b)
	h := hookRecord{Workflow: id, Hash: hashToken(token), CreatedAt: time.Now().UTC(), CreatedBy: by}
	if err := e.hookCol.Put(ctx, id, h); err != nil {
		return "", err
	}
	e.dmu.Lock()
	if e.hooks == nil {
		e.hooks = map[string]hookRecord{}
	}
	e.hooks[id] = h
	e.dmu.Unlock()
	return token, nil
}

// DisableWebhook 关闭流程的 Webhook。
func (e *Engine) DisableWebhook(ctx context.Context, id string) error {
	if err := e.hookCol.Delete(ctx, id); err != nil {
		return err
	}
	e.dmu.Lock()
	delete(e.hooks, id)
	e.dmu.Unlock()
	return nil
}

// CheckWebhook 校验流程自己的 Webhook 令牌。
func (e *Engine) CheckWebhook(id, token string) bool {
	e.dmu.RLock()
	h, ok := e.hooks[id]
	e.dmu.RUnlock()
	if !ok || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(h.Hash), []byte(hashToken(token))) == 1
}

func hashToken(t string) string {
	s := sha256.Sum256([]byte(t))
	return hex.EncodeToString(s[:])
}

// ---- YAML 导入导出 ----

// ToYAML 把流程定义导出成 YAML。
func ToYAML(d Definition) (string, error) {
	b, err := yaml.Marshal(d)
	return string(b), err
}

// FromYAML 解析 YAML 流程定义并校验。
func FromYAML(src string) (Definition, error) {
	var d Definition
	if err := yaml.Unmarshal([]byte(src), &d); err != nil {
		return Definition{}, fmt.Errorf("%w: YAML 格式错误：%v", ErrInvalid, err)
	}
	if err := Validate(d); err != nil {
		return Definition{}, err
	}
	return d, nil
}

// ---- 单步调试 ----

// DebugResult 是单步调试的结果。
type DebugResult struct {
	StepResult
	// Next 是条件节点会走向的步骤。
	Next string `json:"next,omitempty"`
	Note string `json:"note,omitempty"`
}

// DebugStep 用给定的输入和前面步骤的模拟输出单独运行一个步骤。
// 写操作（会修改数据的工具和 HTTP 请求）不真正执行，只返回将要发送的参数。不记运行记录。
func (e *Engine) DebugStep(ctx context.Context, d Definition, stepID string, inputs map[string]string, mock map[string]any) (DebugResult, error) {
	i := indexOf(d, stepID)
	if i < 0 {
		return DebugResult{}, fmt.Errorf("步骤 %s 不存在", stepID)
	}
	step := d.Steps[i]
	if err := validateStep(step); err != nil {
		return DebugResult{}, err
	}
	if inputs == nil {
		inputs = map[string]string{}
	}
	for _, in := range d.Inputs {
		if inputs[in.Name] == "" && in.Default != "" {
			inputs[in.Name] = in.Default
		}
	}
	run := &Run{Inputs: inputs, outputs: map[string]any{}}
	for k, v := range mock {
		run.outputs[k] = normalizeJSON(v)
	}
	start := time.Now()
	res := DebugResult{StepResult: StepResult{ID: step.ID, Name: step.Name, Type: step.Type, StartedAt: start.UTC()}}
	done := func(in, out any, err error) (DebugResult, error) {
		res.Input, res.Output = in, out
		res.DurationMS = time.Since(start).Milliseconds()
		res.Status = "succeeded"
		if err != nil {
			res.Status, res.Error = "failed", err.Error()
		}
		return res, nil
	}
	switch step.Type {
	case "condition":
		expr := asString(e.resolve(step.If, run))
		ok := evalCondition(expr)
		if ok {
			res.Next = step.Then
		} else {
			res.Next = firstNonEmpty(step.Else, nextOf(d, step))
		}
		return done(expr, map[string]any{"result": ok}, nil)
	case "approval":
		res.Note = "审批节点在正式运行时会暂停，等有权限的成员通过或驳回"
		return done(asString(e.resolve(step.Message, run)), map[string]any{"approved": true}, nil)
	case "notify":
		res.Status, res.Note = "skipped", "通知节点在调试时不实际发送外部消息，只显示将要发送的内容"
		res.Input = map[string]any{
			"channel": step.Channel,
			"title":   asString(e.resolve(step.Title, run)),
			"message": asString(e.resolve(step.Message, run)),
		}
		return res, nil
	case "end":
		var out any
		if step.Output != "" {
			out = e.resolve(step.Output, run)
		} else if d.Output != "" {
			out = e.resolve(d.Output, run)
		}
		return done(nil, out, nil)
	case "tool":
		tool, ok := e.Tools.Get(step.Tool)
		if !ok {
			return done(nil, nil, fmt.Errorf("工具 %s 不存在", step.Tool))
		}
		args, _ := e.resolveAny(step.Args, run).(map[string]any)
		if tool.Risk.NeedsConfirm() {
			res.Status, res.Note = "skipped", "这是写操作，调试时不执行，只显示将要发送的参数"
			res.Input = args
			return res, nil
		}
		out, err := e.runOne(ctx, run, step)
		return done(args, out, err)
	case "http":
		c, err := e.prepareHTTP(step, run)
		if err != nil {
			return done(c.masked(), nil, err)
		}
		if httpWrites(c.Method) {
			res.Status, res.Note = "skipped", "这是会修改数据的请求，调试时不发送，只显示将要发送的内容"
			res.Input = c.masked()
			return res, nil
		}
		out, err := e.doHTTP(ctx, step, c)
		return done(c.masked(), out, err)
	case "loop":
		tmp := &Run{Inputs: inputs, outputs: run.outputs, Status: "running"}
		body := *step.Do
		if body.Type == "tool" || (body.Type == "http" && httpWrites(body.Method)) {
			if body.Type == "http" || e.toolWrites(body.Tool) {
				items, err := toList(e.resolve(step.Items, run))
				res.Status, res.Note = "skipped", "循环体会修改数据，调试时不执行，只显示要遍历的列表"
				res.Input = items
				if err != nil {
					res.Status, res.Error = "failed", err.Error()
				}
				return res, nil
			}
		}
		dd := Definition{ID: d.ID, Steps: []Step{step}}
		e.runLoop(ctx, dd, tmp, step)
		if len(tmp.Steps) == 0 {
			return done(nil, nil, errors.New("循环没有结果"))
		}
		r := tmp.Steps[len(tmp.Steps)-1]
		res.StepResult = r
		return res, nil
	}
	in, out, err := e.execSimple(ctx, run, step)
	if step.Type == "agent" {
		res.Note = "智能体节点里的写操作只预演、不执行"
	}
	return done(in, out, err)
}

func (e *Engine) toolWrites(name string) bool {
	if e.Tools == nil {
		return false
	}
	t, ok := e.Tools.Get(name)
	return ok && t.Risk.NeedsConfirm()
}
