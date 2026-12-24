<script setup lang="ts">
import { ChevronRight, Folder, LoaderCircle } from '@lucide/vue'
import { computed, onMounted, reactive, ref } from 'vue'
import type { Entry } from '../api/models'
import { folderTreeChildren, loadFolderTree, routeURL } from '../state/navigation'

const props = withDefaults(defineProps<{ path: string; depth?: number }>(), { depth: 0 })
const emit = defineEmits<{ navigate: [] }>()

const expandedPaths = reactive(new Set<string>(props.depth === 0 ? [props.path] : []))
const loading = ref(false)
const children = computed<Entry[]>(() => folderTreeChildren.get(props.path) ?? [])

async function loadFor(path: string): Promise<void> {
  try {
    await loadFolderTree(path)
  } catch {
    // Tree stays quiet on listing errors; main view reports them.
  }
}
async function toggleNode(path: string): Promise<void> {
  if (expandedPaths.has(path)) {
    expandedPaths.delete(path)
    return
  }
  expandedPaths.add(path)
  if (!folderTreeChildren.has(path)) {
    loading.value = true
    await loadFor(path)
    loading.value = false
  }
}

onMounted(() => {
  if (props.depth === 0 && !folderTreeChildren.has(props.path)) void loadFor(props.path)
})
</script>

<template>
  <div class="folder-tree">
    <div v-for="dir in children" :key="dir.path" class="folder-tree-node">
      <div class="folder-tree-row" :style="{ paddingLeft: depth * 14 + 6 + 'px' }">
        <button
          type="button"
          class="folder-tree-toggle"
          :aria-expanded="expandedPaths.has(dir.path)"
          :aria-label="dir.name"
          @click.stop="toggleNode(dir.path)"
        >
          <ChevronRight :size="13" :class="{ rotated: expandedPaths.has(dir.path) }" />
        </button>
        <a
          class="folder-tree-link"
          :href="routeURL('files', dir.path)"
          :title="dir.path"
          @click="emit('navigate')"
        >
          <Folder :size="14" aria-hidden="true" class="tree-folder-icon" />
          <span class="truncate">{{ dir.name }}</span>
        </a>
      </div>
      <FolderTree
        v-if="expandedPaths.has(dir.path)"
        :path="dir.path"
        :depth="depth + 1"
        @navigate="emit('navigate')"
      />
    </div>
    <p v-if="loading" class="folder-tree-loading">
      <LoaderCircle :size="12" class="spin" aria-hidden="true" />
    </p>
  </div>
</template>
