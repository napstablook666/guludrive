import { reactive, ref } from 'vue'
import { api } from '../api/client.ts'
import type { Entry } from '../api/models'

type View = 'files' | 'accounts' | 'settings'
function readRoute(): { view: View; path: string } {
  const [name, query = ''] = location.hash.slice(1).split('?')
  const view = name === '/accounts' ? 'accounts' : name === '/settings' ? 'settings' : 'files'
  const path = new URLSearchParams(query).get('path') || '/'
  return { view, path: path.startsWith('/') ? path : '/' }
}
export const route = ref(readRoute())
window.addEventListener('hashchange', () => {
  route.value = readRoute()
})
export function routeURL(view: View, path = '/'): string {
  return (
    '#/' +
    view +
    (view === 'files' && path !== '/' ? '?' + new URLSearchParams({ path }).toString() : '')
  )
}
export function navigate(view: View, path = '/'): void {
  location.hash = routeURL(view, path)
}

// Sidebar folder tree cache: shared across expanded nodes, refreshed after
// uploads or file operations so the tree never grows stale.
export const folderTreeChildren = reactive(new Map<string, Entry[]>())
const treePending = new Map<string, Promise<Entry[]>>()

export async function loadFolderTree(path: string, force = false): Promise<Entry[]> {
  if (!force && folderTreeChildren.has(path)) return folderTreeChildren.get(path)!
  const pending = treePending.get(path)
  if (pending) return pending
  const task = api
    .list(path)
    .then((listing) => {
      const dirs = listing.entries
        .filter((entry) => entry.isDir)
        .sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true }))
      folderTreeChildren.set(path, dirs)
      return dirs
    })
    .finally(() => {
      treePending.delete(path)
    })
  treePending.set(path, task)
  return task
}

export function invalidateFolderTree(path?: string): void {
  if (!path) {
    folderTreeChildren.clear()
    return
  }
  folderTreeChildren.delete(path)
  for (const key of [...folderTreeChildren.keys()]) {
    if (key.startsWith(path === '/' ? '/' : path + '/')) folderTreeChildren.delete(key)
  }
}
