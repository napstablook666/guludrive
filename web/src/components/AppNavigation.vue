<script setup lang="ts">
import { Copy, Globe, HardDrive, RefreshCw, Server, Settings, Users } from '@lucide/vue'
import { ref } from 'vue'
import { copyText } from '../lib/clipboard'
import { t } from '../lib/i18n'
import { notify, reportError } from '../state/feedback'
import { route, routeURL } from '../state/navigation'
import { buckets, refreshBuckets } from '../state/workspace'
import FolderTree from './FolderTree.vue'

const emit = defineEmits<{ navigate: [] }>()
const refreshingBuckets = ref(false)

async function reloadBuckets(): Promise<void> {
  if (refreshingBuckets.value) return
  refreshingBuckets.value = true
  try {
    await refreshBuckets()
  } catch (error) {
    reportError(error)
  } finally {
    refreshingBuckets.value = false
  }
}

const origin = window.location.origin
async function copyWebdav(): Promise<void> {
  const value = origin + '/dav'
  const copied = await copyText(value, undefined, { title: t('webdavAddress'), close: t('close') })
  if (copied) notify('copied')
}
</script>

<template>
  <div class="nav-content">
    <nav :aria-label="t('menu')" class="main-navigation">
      <a
        :href="routeURL('files')"
        class="side-nav-item"
        :class="{ active: route.view === 'files' }"
        :aria-current="route.view === 'files' ? 'page' : undefined"
        @click="emit('navigate')"
      >
        <HardDrive :size="18" aria-hidden="true" />
        <span>{{ t('files') }}</span>
      </a>
      <a
        :href="routeURL('accounts')"
        class="side-nav-item"
        :class="{ active: route.view === 'accounts' }"
        :aria-current="route.view === 'accounts' ? 'page' : undefined"
        @click="emit('navigate')"
      >
        <Users :size="18" aria-hidden="true" />
        <span>{{ t('accounts') }}</span>
      </a>
      <a
        :href="routeURL('settings')"
        class="side-nav-item"
        :class="{ active: route.view === 'settings' }"
        :aria-current="route.view === 'settings' ? 'page' : undefined"
        @click="emit('navigate')"
      >
        <Settings :size="18" aria-hidden="true" />
        <span>{{ t('settings') }}</span>
      </a>
    </nav>

    <div class="sidebar-section-head">
      <span class="sidebar-section-label">
        {{ t('buckets') }}
        <span class="bucket-count">{{ buckets.length }}</span>
      </span>
      <button
        type="button"
        class="icon-button tiny"
        :class="{ spin: refreshingBuckets }"
        :aria-label="t('refresh')"
        :title="t('refresh')"
        @click="reloadBuckets"
      >
        <RefreshCw :size="14" aria-hidden="true" />
      </button>
    </div>

    <nav class="bucket-tree-nav" :aria-label="t('buckets')">
      <a
        class="tree-root-link"
        :class="{ active: route.view === 'files' && route.path === '/' }"
        :href="routeURL('files', '/')"
        @click="emit('navigate')"
      >
        <Server :size="16" aria-hidden="true" />
        <span>{{ t('root') }}</span>
      </a>
      <FolderTree :path="'/'" :depth="0" @navigate="emit('navigate')" />
    </nav>

    <div class="sidebar-webdav" :title="origin + '/dav'">
      <Globe :size="14" aria-hidden="true" />
      <span class="sidebar-webdav-label">WebDAV</span>
      <button
        type="button"
        class="icon-button tiny"
        :aria-label="t('copyField', { label: t('webdavAddress') })"
        :title="t('copyField', { label: t('webdavAddress') }) + ' · ' + origin + '/dav'"
        @click="copyWebdav"
      >
        <Copy :size="13" aria-hidden="true" />
      </button>
    </div>
  </div>
</template>
