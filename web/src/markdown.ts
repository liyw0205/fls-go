// Minimal, safe Markdown renderer for release notes (escapes HTML, sanitizes links).
export function escapeHtml(value: string): string {
  return value.replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[ch] || ch)
}

function inline(text: string): string {
  let s = escapeHtml(text)
  // Inline code first (protect from other inline formatting)
  const codes: string[] = []
  s = s.replace(/`([^`]+)`/g, (_, c) => { codes.push(`<code>${c}</code>`); return `\u0000${codes.length - 1}\u0000` })
  // Bold / italic
  s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>')
  s = s.replace(/(^|[^*])\*([^*]+)\*/g, '$1<em>$2</em>')
  // Links (http/https only)
  s = s.replace(/\[([^\]]+)\]\(([^)]+)\)/g, (_full, label, href) => {
    const clean = String(href).trim()
    if (!/^https?:\/\/[^\s]+$/i.test(clean)) return label
    return `<a href="${escapeHtml(clean)}" target="_blank" rel="noopener noreferrer">${label}</a>`
  })
  s = s.replace(/\u0000(\d+)\u0000/g, (_, i) => codes[Number(i)] || '')
  return s
}

export function renderMarkdown(md: string): string {
  const lines = String(md || '').replace(/\r\n/g, '\n').split('\n')
  const html: string[] = []
  let i = 0
  while (i < lines.length) {
    const line = lines[i]!
    // Fenced code block
    if (/^```/.test(line.trim())) {
      const buf: string[] = []
      i++
      while (i < lines.length && !/^```/.test(lines[i]!.trim())) { buf.push(lines[i]!); i++ }
      i++ // skip closing fence
      html.push(`<pre><code>${escapeHtml(buf.join('\n'))}</code></pre>`)
      continue
    }
    // Heading
    const h = line.match(/^(#{1,4})\s+(.+)$/)
    if (h) { html.push(`<h${h[1]!.length}>${inline(h[2]!)}</h${h[1]!.length}>`); i++; continue }
    // Horizontal rule
    if (/^\s*([-*_])\s*(?:\1\s*){2,}$/.test(line)) { html.push('<hr>'); i++; continue }
    // Table
    if (line.includes('|') && i + 1 < lines.length && /^\s*\|?\s*:?-{3,}/.test(lines[i + 1]!)) {
      const splitRow = (row: string) => row.trim().replace(/^\||\|$/g, '').split('|').map(c => inline(c.trim()))
      const head = splitRow(line)
      i += 2
      const body: string[][] = []
      while (i < lines.length && lines[i]!.includes('|') && lines[i]!.trim()) { body.push(splitRow(lines[i]!)); i++ }
      html.push('<table><thead><tr>' + head.map(c => `<th>${c}</th>`).join('') + '</tr></thead><tbody>' +
        body.map(r => '<tr>' + r.map(c => `<td>${c}</td>`).join('') + '</tr>').join('') + '</tbody></table>')
      continue
    }
    // Unordered list
    if (/^\s*[-*+]\s+/.test(line)) {
      const items: string[] = []
      while (i < lines.length && /^\s*[-*+]\s+/.test(lines[i]!)) {
        items.push(`<li>${inline(lines[i]!.replace(/^\s*[-*+]\s+/, ''))}</li>`)
        i++
      }
      html.push('<ul>' + items.join('') + '</ul>')
      continue
    }
    // Ordered list
    if (/^\s*\d+\.\s+/.test(line)) {
      const items: string[] = []
      while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i]!)) {
        items.push(`<li>${inline(lines[i]!.replace(/^\s*\d+\.\s+/, ''))}</li>`)
        i++
      }
      html.push('<ol>' + items.join('') + '</ol>')
      continue
    }
    // Blockquote
    if (/^\s*>\s?/.test(line)) { html.push(`<blockquote>${inline(line.replace(/^\s*>\s?/, ''))}</blockquote>`); i++; continue }
    if (!line.trim()) { i++; continue }
    html.push(`<p>${inline(line)}</p>`)
    i++
  }
  return html.join('\n')
}
