import { marked } from 'marked'

const renderer = new marked.Renderer()
renderer.html = () => ''

export function sanitizeHtml(html) {
  const doc = new DOMParser().parseFromString(`<div>${html}</div>`, 'text/html')
  const root = doc.body.firstElementChild
  if (!root) return ''
  root.querySelectorAll('script,style,iframe,object,embed,form,svg,math,link,meta,img').forEach(node => node.remove())
  root.querySelectorAll('*').forEach(node => {
    for (const attr of [...node.attributes]) {
      const name = attr.name.toLowerCase()
      const value = attr.value.trim()
      if (name.startsWith('on') || name === 'style' || name === 'src' || name === 'srcset' || name === 'action' || name === 'formaction') node.removeAttribute(attr.name)
      if (name === 'href' && !/^(https?:|mailto:|#|\/(?!\/))/i.test(value)) node.removeAttribute(attr.name)
    }
    if (node.tagName === 'A' && node.getAttribute('href')) {
      node.setAttribute('target', '_blank')
      node.setAttribute('rel', 'noopener noreferrer')
    }
  })
  return root.innerHTML
}

export function renderSafeMarkdown(value, { normalize = input => String(input || ''), breaks = true } = {}) {
  const html = marked.parse(normalize(value), { gfm: true, breaks, renderer })
  return sanitizeHtml(html)
}
