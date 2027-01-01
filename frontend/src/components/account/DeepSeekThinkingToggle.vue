<template>
  <div class="flex items-center justify-between gap-4 border-t border-gray-200 pt-4 dark:border-dark-600">
    <div>
      <span class="input-label mb-0">{{ t('admin.accounts.openai.splitDeepSeekThinking') }}</span>
      <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
        {{ t('admin.accounts.openai.splitDeepSeekThinkingHint') }}
      </p>
    </div>
    <Toggle
      v-model="enabled"
      data-testid="deepseek-thinking-toggle"
      :aria-label="t('admin.accounts.openai.splitDeepSeekThinking')"
    />
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Toggle from '@/components/common/Toggle.vue'

const { t } = useI18n()
const enabled = defineModel<boolean>({ required: true })
</script>
