<template>
  <section ref="tableRoot" class="result-table scroll-mt-20 rounded-lg border border-gray-200 bg-white dark:border-dark-700 dark:bg-dark-800">
    <div class="flex items-center justify-between gap-2 px-4 py-3">
      <h2 class="text-sm font-semibold text-gray-900 dark:text-white">{{ title }}</h2>
      <span class="text-xs tabular-nums text-gray-500 dark:text-gray-400" aria-live="polite">
        {{ t('common.resultCount', { count: total }) }}
      </span>
    </div>
    <slot name="description" />
    <div class="toolbar grid items-center gap-2 px-4 pb-3">
      <label class="search relative">
        <Icon name="search" size="sm" class="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-gray-400" aria-hidden="true" />
        <input
          v-model="search"
          type="search"
          class="input pl-9"
          :aria-label="placeholder"
          :placeholder="placeholder"
          @keydown.enter="!$event.isComposing && apply({})"
        />
      </label>
      <select
        v-for="filter in filters"
        :key="filter.key"
        class="input min-w-0 truncate"
        :class="{ 'text-primary-700 dark:text-primary-300': query[filter.key] }"
        :name="filter.key"
        :aria-label="filter.label"
        :value="query[filter.key] || ''"
        @change="apply({ [filter.key]: ($event.target as HTMLSelectElement).value })"
      >
        <option value="">{{ filter.label }}</option>
        <option v-for="option in filter.options" :key="option.value" :value="option.value">{{ option.label }}</option>
      </select>
      <div class="mobile-sort min-w-0 gap-1">
        <select
          class="input min-w-0"
          :aria-label="t('common.sortBy')"
          :value="sortBy"
          @change="sort(($event.target as HTMLSelectElement).value)"
        >
          <option value="">{{ t('common.sortBy') }}</option>
          <option v-for="column in columns" :key="column.key" :value="column.key">{{ column.label }}</option>
        </select>
        <button
          v-if="sortBy"
          type="button"
          class="btn btn-secondary shrink-0 px-2"
          :aria-label="ascending ? t('common.sortDescending') : t('common.sortAscending')"
          @click="sort(sortBy)"
        >
          <Icon :name="ascending ? 'arrowUp' : 'arrowDown'" size="sm" aria-hidden="true" />
        </button>
      </div>
      <button
        type="button"
        class="btn btn-secondary"
        data-test="reset-query"
        :disabled="!search && !Object.keys(query).length"
        @click="reset"
      >{{ t('common.reset') }}</button>
    </div>
    <table class="w-full table-fixed border-separate border-spacing-0 text-left text-sm" :aria-label="title" :aria-busy="loading">
      <thead class="sticky top-16 z-10 bg-gray-50 text-xs text-gray-600 dark:bg-dark-900 dark:text-gray-300">
        <tr>
          <th
            v-for="column in columns"
            :key="column.key"
            scope="col"
            :class="column.class"
            :aria-sort="sortBy === column.key ? (ascending ? 'ascending' : 'descending') : undefined"
          >
            <button
              type="button"
              :data-sort="column.key"
              class="inline-flex max-w-full items-center gap-1 rounded py-2.5 hover:text-primary-600 focus-visible:ring-2 focus-visible:ring-primary-500"
              :class="{ 'text-primary-700 dark:text-primary-300': sortBy === column.key }"
              :title="column.title"
              @click="sort(column.key)"
            >
              {{ column.label }}
              <Icon :name="sortBy !== column.key ? 'sort' : ascending ? 'arrowUp' : 'arrowDown'" size="sm" class="shrink-0" aria-hidden="true" />
            </button>
          </th>
          <slot name="actions" />
        </tr>
      </thead>
      <slot v-if="total && !error" />
      <tbody v-else class="empty">
        <tr><td :colspan="columns.length + 1" class="px-4 py-10 text-center text-gray-500 dark:text-gray-400" role="status">
          <span v-if="error" role="alert" class="text-red-700 dark:text-red-300">
            {{ error }}
            <button type="button" class="ml-2 font-medium underline" @click="emit('retry')">{{ t('common.retry') }}</button>
          </span>
          <template v-else>{{ loading ? t('common.loading') : filtered ? t('common.noMatchingResults') : emptyText }}</template>
        </td></tr>
      </tbody>
    </table>
    <Pagination
      v-if="total && !error"
      class="border-t border-gray-100 px-4 py-3 dark:border-dark-700"
      compact
      show-mobile-page-size
      :page="page"
      :total="total"
      :page-size="pageSize"
      :page-size-options="[20, 50, 100]"
      @update:page="showTableStart(); emit('page', $event)"
      @update:page-size="showTableStart(); emit('pageSize', $event)"
    />
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/common/widgets/icons/Icon.vue'
import Pagination from './Pagination.vue'

const props = defineProps<{
  title: string
  placeholder: string
  emptyText: string
  error?: string
  loading: boolean
  page: number
  pageSize: number
  total: number
  filters: { key: string; label: string; options: { value: string; label: string }[] }[]
  columns: { key: string; label: string; class?: string; title?: string }[]
  query: Record<string, string>
  defaultSort?: { key: string; order: 'asc' | 'desc' }
}>()
const emit = defineEmits<{
  retry: []
  query: [query: Record<string, string>]
  page: [page: number]
  pageSize: [size: number]
}>()
const { t } = useI18n()
const tableRoot = ref<HTMLElement>()
const search = ref(props.query.search || '')
const filtered = computed(() => props.query.search || props.filters.some(filter => props.query[filter.key]))
const sortBy = computed(() => props.query.sort_by || props.defaultSort?.key || '')
const ascending = computed(() => (props.query.sort_order || props.defaultSort?.order) === 'asc')

watch(search, (value, _, onCleanup) => {
  if (value.trim() === (props.query.search || '')) return
  const timer = setTimeout(() => apply({}), value ? 300 : 0)
  onCleanup(() => clearTimeout(timer))
})

function showTableStart() {
  const root = tableRoot.value
  if (root && root.getBoundingClientRect().top < 0) root.scrollIntoView({ block: 'start' })
}

function apply(changes: Record<string, string>) {
  const next = { ...props.query, ...changes, search: search.value.trim() }
  if (Object.keys(changes).length === 0 && next.search === (props.query.search || '')) return
  emit('query', Object.fromEntries(Object.entries(next).filter(([, value]) => value)))
}

function sort(key: string) {
  apply({ sort_by: key, sort_order: key ? (key === sortBy.value && ascending.value ? 'desc' : 'asc') : '' })
}

function reset() {
  search.value = ''
  emit('query', {})
}
</script>

<style scoped>
.result-table {
  container-type: inline-size;
}
.toolbar {
  grid-template-columns: minmax(12rem, 2.5fr) repeat(3, minmax(0, 1fr)) auto;
}
.toolbar .input, .toolbar .btn {
  @apply h-9 py-1.5 text-sm;
}
.toolbar select { @apply pl-2 pr-1; }
.mobile-sort { display: none; }
th, :slotted(th[scope="col"]) {
  @apply border-y px-2 font-medium;
}
th:first-child { @apply pl-4; }
:slotted(th:last-child) { @apply pr-4; }

@container (max-width: 56rem) {
  table, .empty, .empty tr, .empty td { display: block; }
  thead { display: none; }
  table { @apply border-t; }
  .toolbar { grid-template-columns: repeat(4, minmax(0, 1fr)); }
  .search { grid-column: span 2; }
  .mobile-sort { display: flex; grid-column: span 2; }
}
@container (max-width: 38rem) {
  .toolbar { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .search { grid-column: span 2; }
  .mobile-sort { grid-row: 4; grid-column: span 2; }
}
</style>
