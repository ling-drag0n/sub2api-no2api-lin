<template>
  <div class="card" data-settings-section="gateway-http-tool-compat">
    <div class="border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <h2 class="text-lg font-semibold text-gray-900 dark:text-white">
        {{ t("admin.settings.httpToolCompat.title") }}
      </h2>
      <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
        {{ t("admin.settings.httpToolCompat.description") }}
      </p>
    </div>

    <div class="space-y-5 py-6 pl-6 pr-10 sm:pr-6">
      <div
        v-if="loading"
        class="text-sm text-gray-500 dark:text-gray-400"
        data-testid="http-tool-compat-loading"
      >
        {{ t("common.loading") }}
      </div>

      <template v-else>
        <p
          v-if="!canEdit && !loadFailed"
          class="border border-blue-200 bg-blue-50 px-3 py-2 text-sm text-blue-800 dark:border-blue-800 dark:bg-blue-950/40 dark:text-blue-200"
          data-testid="http-tool-compat-read-only"
          role="status"
        >
          {{ t("admin.settings.httpToolCompat.readOnlyDelegated") }}
        </p>

        <div
          v-if="loadFailed"
          class="border border-amber-200 bg-amber-50 px-3 py-2 text-sm text-amber-800 dark:border-amber-800 dark:bg-amber-950/40 dark:text-amber-200"
          data-testid="http-tool-compat-load-failed"
          role="alert"
        >
          {{ t("admin.settings.httpToolCompat.loadFailed") }}
          <button type="button" class="btn btn-secondary btn-sm" :disabled="saving" @click="load">
            {{ t("admin.settings.httpToolCompat.retry") }}
          </button>
        </div>

        <div class="space-y-1">
          <label
            class="input-label"
            for="http-tool-compat-mode"
          >
            {{ t("admin.settings.httpToolCompat.mode") }}
          </label>
          <select
            id="http-tool-compat-mode"
            v-model="form.mode"
            :disabled="saving || loadFailed || !canEdit"
            class="input w-full sm:max-w-md"
            data-testid="http-tool-compat-mode"
          >
            <option value="off">
              {{ t("admin.settings.httpToolCompat.modeOff") }}
            </option>
            <option value="shadow">
              {{ t("admin.settings.httpToolCompat.modeShadow") }}
            </option>
            <option value="on">
              {{ t("admin.settings.httpToolCompat.modeOn") }}
            </option>
          </select>
          <p class="break-words text-xs text-gray-500 dark:text-gray-400">
            {{
              form.mode === "shadow"
                ? t("admin.settings.httpToolCompat.shadowHint")
                : form.mode === "on"
                  ? t("admin.settings.httpToolCompat.onHint")
                  : t("admin.settings.httpToolCompat.offHint")
            }}
          </p>
        </div>

        <div class="space-y-1">
          <label
            class="input-label"
            for="http-tool-compat-scope"
          >
            {{ t("admin.settings.httpToolCompat.scope") }}
          </label>
          <select
            id="http-tool-compat-scope"
            v-model="form.scope"
            :disabled="saving || loadFailed || !canEdit"
            class="input w-full sm:max-w-md"
            data-testid="http-tool-compat-scope"
          >
            <option value="selected">
              {{ t("admin.settings.httpToolCompat.scopeSelected") }}
            </option>
            <option value="all">
              {{ t("admin.settings.httpToolCompat.scopeAll") }}
            </option>
          </select>
          <p class="text-xs text-gray-500 dark:text-gray-400">
            {{ t("admin.settings.httpToolCompat.scopeHint") }}
          </p>
        </div>

        <div
          v-if="form.scope === 'selected'"
          class="space-y-1"
        >
          <label
            class="input-label"
            for="http-tool-compat-api-key-ids"
          >
            {{ t("admin.settings.httpToolCompat.apiKeyIds") }}
          </label>
          <textarea
            id="http-tool-compat-api-key-ids"
            v-model="apiKeyIdsText"
            :disabled="saving || loadFailed || !canEdit"
            :aria-invalid="Boolean(apiKeyIdsError)"
            aria-describedby="http-tool-compat-ids-hint"
            autocomplete="off"
            spellcheck="false"
            class="input min-h-24 w-full font-mono text-sm"
            :placeholder="t('admin.settings.httpToolCompat.apiKeyIdsPlaceholder')"
            data-testid="http-tool-compat-api-key-ids"
          />
          <p id="http-tool-compat-ids-hint" class="text-xs text-gray-500 dark:text-gray-400">
            {{ t("admin.settings.httpToolCompat.apiKeyIdsHint") }}
          </p>
          <p
            v-if="apiKeyIdsError"
            role="alert"
            class="text-sm text-red-600 dark:text-red-400"
            data-testid="http-tool-compat-validation-error"
          >
            {{ apiKeyIdsError }}
          </p>
        </div>

        <div
          class="border-t border-gray-100 pt-4 text-sm dark:border-dark-700"
          :class="saved?.mode === 'off' && !loadFailed
            ? 'text-green-700 dark:text-green-300'
            : 'text-amber-700 dark:text-amber-300'"
          role="status"
          data-testid="http-tool-compat-effective-state"
        >
          {{ savedState }}
          <span v-if="dirty && !loadFailed" class="ml-2 text-amber-700 dark:text-amber-300">
            {{ t("admin.settings.httpToolCompat.pending") }}
          </span>
        </div>

        <div
          class="flex flex-wrap justify-end gap-2 border-t border-gray-100 pt-4 dark:border-dark-700"
        >
          <button
            type="button"
            class="btn btn-secondary btn-sm"
            :disabled="saving || !canEdit"
            data-testid="http-tool-compat-restore"
            @click="restoreDefaults"
          >
            {{ t("admin.settings.httpToolCompat.restore") }}
          </button>
          <button
            type="button"
            class="btn btn-primary btn-sm"
            :disabled="saving || Boolean(apiKeyIdsError) || loadFailed || !canEdit"
            data-testid="http-tool-compat-save"
            @click="save"
          >
            {{ saving ? t("common.saving") : t("admin.settings.httpToolCompat.save") }}
          </button>
        </div>
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from "vue";
import { useI18n } from "vue-i18n";
import { useAuthStore } from "@/features/auth";
import { useAppStore } from "@/core/stores/appStore";
import { extractApiErrorMessage } from "@/core/utils/apiError";
import {
  getHttpToolCompatSettings,
  updateHttpToolCompatSettings,
  type HttpToolCompatSettings,
} from "@/features/admin-settings/data/datasources/httpToolCompatDatasource";

const { t } = useI18n();
const authStore = useAuthStore();
const appStore = useAppStore();

const defaults: HttpToolCompatSettings = {
  mode: "off",
  scope: "selected",
  api_key_ids: [],
};

const form = reactive({ mode: defaults.mode, scope: defaults.scope });
const saved = ref<HttpToolCompatSettings>();
const apiKeyIdsText = ref("");
const loading = ref(true);
const loadFailed = ref(false);
const saving = ref(false);
const canEdit = computed(() => authStore.isAdmin);

const ids = computed(() => {
  if (form.scope === "all") return [];
  const tokens = apiKeyIdsText.value.split(/[\s,，、]+/).filter(Boolean);
  return [...new Set(tokens.map((token) => /^\d+$/.test(token) ? Number(token) : NaN))].sort((a, b) => a - b);
});

const apiKeyIdsError = computed(() => {
  if (ids.value.some((id) => !Number.isSafeInteger(id) || id <= 0)) {
    return t("admin.settings.httpToolCompat.invalidApiKeyIds");
  }
  if (ids.value.length > 100) {
    return t("admin.settings.httpToolCompat.tooManyApiKeyIds");
  }
  if (
    form.scope === "selected" &&
    form.mode !== "off" &&
    ids.value.length === 0
  ) {
    return t("admin.settings.httpToolCompat.apiKeyIdsRequired");
  }
  return "";
});

const dirty = computed(() => saved.value && (
  form.mode !== saved.value.mode ||
  form.scope !== saved.value.scope ||
  ids.value.join(",") !== saved.value.api_key_ids.join(",")
));

const savedState = computed(() => {
  const value = saved.value;
  if (loadFailed.value || !value) return t("admin.settings.httpToolCompat.stateUnknown");
  const labels = {
    off: t("admin.settings.httpToolCompat.modeOff"),
    shadow: t("admin.settings.httpToolCompat.modeShadow"),
    on: t("admin.settings.httpToolCompat.modeOn"),
  };
  return t("admin.settings.httpToolCompat.effective", {
    mode: labels[value.mode],
    scope: value.scope === "all"
      ? t("admin.settings.httpToolCompat.scopeAll")
      : t("admin.settings.httpToolCompat.selectedCount", { count: value.api_key_ids.length }),
  });
});

function applySettings(value: HttpToolCompatSettings): void {
  if (!value || !["off", "shadow", "on"].includes(value.mode) ||
      !["all", "selected"].includes(value.scope) || !Array.isArray(value.api_key_ids) ||
      value.api_key_ids.some((id) => !Number.isSafeInteger(id) || id <= 0) ||
      value.api_key_ids.length > 100 ||
      (value.scope === "all" && value.api_key_ids.length !== 0) ||
      (value.scope === "selected" && value.mode !== "off" && value.api_key_ids.length === 0)) {
    throw new Error(t("admin.settings.httpToolCompat.stateUnknown"));
  }
  saved.value = value;
  form.mode = value.mode;
  form.scope = value.scope;
  apiKeyIdsText.value = value.api_key_ids.join("\n");
  loadFailed.value = false;
}

async function load(): Promise<void> {
  loading.value = true;
  loadFailed.value = false;
  try {
    applySettings(await getHttpToolCompatSettings());
  } catch (error: unknown) {
    loadFailed.value = true;
    appStore.showError(
      extractApiErrorMessage(
        error,
        t("admin.settings.httpToolCompat.loadFailed"),
      ),
    );
  } finally {
    loading.value = false;
  }
}

function save(): void {
  if (canEdit.value && !apiKeyIdsError.value && !loadFailed.value) {
    void persist({ ...form, api_key_ids: ids.value });
  }
}

function restoreDefaults(): void {
  if (!canEdit.value) return;
  void persist(defaults, true);
}

async function persist(value: HttpToolCompatSettings, reset = false): Promise<void> {
  if (saving.value || !canEdit.value) return;
  saving.value = true;
  try {
    applySettings(await updateHttpToolCompatSettings(value));
    appStore.showSuccess(reset
      ? t("admin.settings.httpToolCompat.restored")
      : t("admin.settings.httpToolCompat.saved"));
  } catch (error: unknown) {
    // 请求超时时，服务端可能已经生效，不能把草稿或旧值当成实际状态。
    loadFailed.value = true;
    appStore.showError(
      extractApiErrorMessage(
        error,
        reset ? t("admin.settings.httpToolCompat.restoreFailed") : t("admin.settings.httpToolCompat.saveFailed"),
      ),
    );
  } finally {
    saving.value = false;
  }
}

onMounted(load);
</script>
