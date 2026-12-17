package tools

import "context"

// Actor 是发起这次工具调用的用户。HTTP 连接器会通过请求头告诉业务系统是谁在操作，
// 例如工单的报修人、审批记录里的操作人：
//
//	X-Dapeng-User            邮箱
//	X-Dapeng-User-Name       姓名（URL 编码，因为请求头只能放 ASCII）
//	X-Dapeng-Workspace       工作空间
//
// 只是告知身份，不是凭证；业务系统的鉴权仍然用连接器里配置的令牌。
type Actor struct {
	Email     string
	Name      string
	Workspace string
}

type actorKey struct{}

// WithActor 把调用者放进 ctx。
func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

// ActorFrom 取出调用者，没有时返回 false。
func ActorFrom(ctx context.Context) (Actor, bool) {
	a, ok := ctx.Value(actorKey{}).(Actor)
	return a, ok && (a.Email != "" || a.Name != "")
}
