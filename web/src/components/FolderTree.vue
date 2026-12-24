<script setup lang="ts">
import { ChevronRight, Folder, FolderOpen, LoaderCircle } from '@lucide/vue'
import { computed, onMounted, reactive, watch } from 'vue'
import type { Entry } from '../api/models'
import { folderTreeChildren, loadFolderTree, route, routeURL } from '../state/navigation'
import { bucketAccounts } from '../state/workspace'

const props = withDefaults(defineProps<{ path: string; depth?: number }>(), { depth: 0 })
const emit = defineEmits<{ navigate: [] }>()

const manualOpen = reactive(new Map<string, boolean>())
const loadingPaths = reactive(new Set<string>())
const children = computed<Entry[]>(() => folderTreeChildren.get(props.path) ?? [])

function isOpen(dir: Entry): boolean {
  const override = manualOpen.get(dir.path)
  if (override !== undefined) return override
  return route.value.path === dir.path || route.value.path.startsWith(dir.path + '/')
}

function ensureLoaded(path: string): void {
  if (folderTreeChildren.has(path) || loadingPaths.has(path)) return
  loadingPaths.add(path)
  loadFolderTree(path)
    .catch(() => {})
    .finally(() => loadingPaths.delete(path))
}

function toggleNode(dir: Entry): void {
  const next = !isOpen(dir)
  manualOpen.set(dir.path, next)
  if (next) ensureLoaded(dir.path)
}

watch(
  () => route.value.path,
  () => {
    for (const dir of children.value) {
      if (isOpen(dir)) ensureLoaded(dir.path)
    }
  },
  { immediate: true },
)
onMounted(() => ensureLoaded(props.path))
</script>

<template>
  <div class="folder-tree">
    <div v-for="dir in children" :key="dir.path" class="folder-tree-node">
      <div
        class="folder-tree-row"
        :class="{ active: route.path === dir.path }"
        :style="{ paddingLeft: depth * 13 + 6 + 'px' }"
      >
        <button
          type="button"
          class="folder-tree-toggle"
          :aria-expanded="isOpen(dir)"
          :aria-label="dir.name"
          @click.stop="toggleNode(dir)"
        >
          <ChevronRight :size="13" :class="{ rotated: isOpen(dir) }" />
        </button>
        <a
          class="folder-tree-link"
          :href="routeURL('files', dir.path)"
          :title="dir.path"
          @click="emit('navigate')"
        >
          <FolderOpen v-if="isOpen(dir)" :size="15" aria-hidden="true" class="tree-folder-icon" />
          <Folder v-else :size="15" aria-hidden="true" class="tree-folder-icon" />
          <span class="folder-tree-label">
            <span class="truncate">{{ dir.name }}</span>
            <small v-if="depth === 0 && bucketAccounts.get(dir.name)" class="truncate">
              {{ bucketAccounts.get(dir.name) }}
            </small>
          </span>
        </a>
      </div>
      <FolderTree
        v-if="isOpen(dir)"
        :path="dir.path"
        :depth="depth + 1"
        @navigate="emit('navigate')"
      />
    </div>
    <p v-for="p in [...loadingPaths].filter((p) => p === props.path)" :key="p" class="folder-tree-loading">
      <LoaderCircle :size="12" class="spin" aria-hidden="true" />
    </p>
  </div>
</template>
