<script setup lang="ts">
import { locale, setLocale } from '../i18n'
</script>

<template>
  <div class="language-switch" role="group" aria-label="Language / 语言">
    <button type="button" :class="{ on: locale === 'zh-CN' }" :aria-pressed="locale === 'zh-CN'" @click="setLocale('zh-CN')">中文</button>
    <button type="button" :class="{ on: locale === 'en-US' }" :aria-pressed="locale === 'en-US'" @click="setLocale('en-US')">English</button>
  </div>
</template>

<style scoped>
.language-switch { display: inline-flex; gap: 6px; }
.language-switch button { min-height: 32px; padding: 4px 10px; border: 1px solid var(--line-strong); border-radius: 8px; background: var(--surface); color: var(--ink-soft); font-size: 13px; line-height: 18px; cursor: pointer; }
.language-switch button.on { border-color: #057a65; background: var(--primary-wash); color: #057a65; font-weight: 600; }
</style>
