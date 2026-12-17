import { Component, type ErrorInfo, type ReactNode } from 'react'

// 页面渲染出错时显示错误和恢复按钮，而不是整页空白。
// key 变化（切换页面）时自动重置，其他页面不受影响。
export class ErrorBoundary extends Component<{ children: ReactNode; area?: string }, { error: Error | null }> {
  state: { error: Error | null } = { error: null }

  static getDerivedStateFromError(error: Error) {
    return { error }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error(`界面出错（${this.props.area ?? '页面'}）：`, error, info.componentStack)
  }

  render() {
    const { error } = this.state
    if (!error) return this.props.children
    return (
      <div className="page">
        <section className="card crash" role="alert">
          <h3>这个页面出了点问题</h3>
          <p className="muted">数据没有丢失。可以先重试；如果一直出现，请把下面的错误信息发给管理员。</p>
          <pre>{error.message}</pre>
          <div className="row">
            <button className="primary" onClick={() => this.setState({ error: null })}>重试</button>
            <button onClick={() => location.reload()}>刷新页面</button>
          </div>
        </section>
      </div>
    )
  }
}
