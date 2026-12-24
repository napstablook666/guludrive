<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, ref } from 'vue'

const props = defineProps<{ x: number; y: number }>()
const emit = defineEmits<{ close: [] }>()
const root = ref<HTMLElement>()
const pos = ref({ x: props.x, y: props.y })

function clamp(): void {
  const el = root.value
  if (!el) return
  const rect = el.getBoundingClientRect()
  const x = Math.max(8, Math.min(props.x, window.innerWidth - rect.width - 8))
  const y = Math.max(8, Math.min(props.y, window.innerHeight - rect.height - 8))
  pos.value = { x, y }
}
function onPointerDown(event: PointerEvent): void {
  if (root.value && !root.value.contains(event.target as Node)) emit('close')
}
function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape') {
    event.stopPropagation()
    emit('close')
  }
}
function onDismiss(): void {
  emit('close')
}

onMounted(async () => {
  clamp()
  await nextTick()
  clamp()
  window.addEventListener('pointerdown', onPointerDown, true)
  window.addEventListener('keydown', onKeydown, true)
  window.addEventListener('resize', onDismiss)
  window.addEventListener('blur', onDismiss)
  window.addEventListener('scroll', onDismiss, true)
})
onBeforeUnmount(() => {
  window.removeEventListener('pointerdown', onPointerDown, true)
  window.removeEventListener('keydown', onKeydown, true)
  window.removeEventListener('resize', onDismiss)
  window.removeEventListener('blur', onDismiss)
  window.removeEventListener('scroll', onDismiss, true)
})
</script>
<template>
  <Teleport to="body">
    <div
      ref="root"
      class="context-menu"
      role="menu"
      :style="{ left: pos.x + 'px', top: pos.y + 'px' }"
      @click.stop
      @contextmenu.prevent
    >
      <slot />
    </div>
  </Teleport>
</template>
