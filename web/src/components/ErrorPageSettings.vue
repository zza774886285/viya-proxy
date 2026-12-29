<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { apiFetch } from '../api'
import { t } from '../i18n'
const props = defineProps<{ csrf: string; admin: boolean; blocked: boolean }>()
const emit = defineEmits<{ busy: [value: boolean]; dirty: [value: boolean] }>()
const form = ref({ root: '', file: '' })
const saved = ref('')
const loading = ref(false), busy = ref(false), error = ref(''), note = ref('')
const dirty = computed(() => !!saved.value && JSON.stringify(form.value) !== saved.value)
onMounted(load)
async function load() {
  loading.value = true; error.value = ''
  try {
    const r = await apiFetch('/api/v1/error-pages')
    if (!r.ok) throw Error(t('读取错误页设置失败'))
    const data = await r.json()
    form.value = { root: data.root || '', file: data.file || '' }
    saved.value = JSON.stringify(form.value)
  } catch (e) { error.value = e instanceof Error ? e.message : t('读取错误页设置失败') }
  finally { loading.value = false }
}
async function write() {
  if (busy.value || props.blocked || !props.admin || !dirty.value) return
  busy.value = true; emit('busy', true); error.value = ''; note.value = ''
  try {
    const r = await apiFetch('/api/v1/error-pages', { method: 'PUT', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': props.csrf }, body: JSON.stringify(form.value) })
    const data = await r.json().catch(() => ({}))
    if (!r.ok) throw Error(t(data.error) || t('保存失败'))
    form.value = { root: data.root || '', file: data.file || '' }
    saved.value = JSON.stringify(form.value)
    note.value = t('错误页设置已保存')
  } catch (e) { error.value = e instanceof Error ? t(e.message) : t('保存失败') }
  finally { busy.value = false; emit('busy', false) }
}
</script>
<template>
  <form v-if="admin" class="settings-group" @submit.prevent="write" autocomplete="off">
    <h4>{{ t('自定义错误页') }}</h4>
    <p v-if="error" class="settings-alert" role="alert">{{ error }}</p>
    <p v-if="note" class="settings-notice success" role="status">{{ note }}</p>
    <label class="settings-row"><span><strong>{{ t('错误页目录') }}</strong><small>{{ t('留空关闭自定义错误页，使用内置 404。') }}</small></span><input v-model="form.root" placeholder="/var/www/errors" autocapitalize="none" spellcheck="false" :disabled="busy||loading||blocked"/></label>
    <label class="settings-row"><span><strong>{{ t('错误页文件') }}</strong><small>{{ t('默认 /404.html，位于上面的目录内。') }}</small></span><input v-model="form.file" placeholder="/404.html" autocapitalize="none" spellcheck="false" :disabled="busy||loading||blocked"/></label>
    <div class="settings-form-actions"><button class="primary" :disabled="busy||loading||blocked||!dirty">{{ busy ? t('正在处理…') : t('保存') }}</button></div>
  </form>
</template>
