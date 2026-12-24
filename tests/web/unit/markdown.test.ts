import { describe, expect, it } from 'vitest'
import { renderMarkdown } from '../../../web/src/markdown'

describe('renderMarkdown', () => {
  it('renders headings, lists, tables, code blocks and links while escaping HTML and unsafe links', () => {
    const html = renderMarkdown('## 更新\n\n- 支持 **面板更新**\n- 命令 `fls-go serve`\n\n[链接](https://example.com) [危险](javascript:alert(1))\n<script>alert(1)</script>\n\n```go\nfmt.Println("ok")\n```')
    expect(html).toContain('<h2>更新</h2>')
    expect(html).toContain('<strong>面板更新</strong>')
    expect(html).toContain('<code>fls-go serve</code>')
    expect(html).toContain('href="https://example.com"')
    expect(html).not.toContain('javascript:')
    expect(html).toContain('&lt;script&gt;')
    expect(html).toContain('<pre><code>')
  })
})
