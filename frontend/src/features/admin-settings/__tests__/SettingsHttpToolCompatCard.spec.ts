import { flushPromises, mount } from "@vue/test-utils";
import { beforeEach, describe, expect, it, vi } from "vitest";
import SettingsHttpToolCompatCard from "@/features/admin-settings/presentation/widgets/settings-tabs/gateway-resilience/SettingsHttpToolCompatCard.vue";

const { authStore, getSettings, updateSettings, showError, showSuccess } = vi.hoisted(() => ({
  authStore: { isAdmin: true },
  getSettings: vi.fn(),
  updateSettings: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
}));

vi.mock(
  "@/features/admin-settings/data/datasources/httpToolCompatDatasource",
  () => ({
    getHttpToolCompatSettings: getSettings,
    updateHttpToolCompatSettings: updateSettings,
  }),
);

vi.mock("@/core/stores/appStore", () => ({
  useAppStore: () => ({ showError, showSuccess }),
}));

vi.mock("@/features/auth", () => ({
  useAuthStore: () => authStore,
}));

vi.mock("vue-i18n", async () => {
  const actual = await vi.importActual<typeof import("vue-i18n")>("vue-i18n");
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  };
});

describe("SettingsHttpToolCompatCard", () => {
  beforeEach(() => {
    authStore.isAdmin = true;
    getSettings.mockReset();
    updateSettings.mockReset();
    showError.mockReset();
    showSuccess.mockReset();
  });

  it("loads the default-off state and sends all required fields", async () => {
    getSettings.mockResolvedValue({
      mode: "off",
      scope: "selected",
      api_key_ids: [],
    });
    updateSettings.mockImplementation(async (settings) => settings);

    const wrapper = mount(SettingsHttpToolCompatCard);
    await flushPromises();

    expect(wrapper.get('[data-testid="http-tool-compat-mode"]').element).toHaveProperty(
      "value",
      "off",
    );
    await wrapper.get('[data-testid="http-tool-compat-save"]').trigger("click");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith({
      mode: "off",
      scope: "selected",
      api_key_ids: [],
    });
  });

  it("keeps delegated administrators read-only", async () => {
    authStore.isAdmin = false;
    getSettings.mockResolvedValue({
      mode: "shadow",
      scope: "selected",
      api_key_ids: [12],
    });

    const wrapper = mount(SettingsHttpToolCompatCard);
    await flushPromises();

    expect(wrapper.get('[data-testid="http-tool-compat-read-only"]').exists()).toBe(true);
    for (const selector of [
      '[data-testid="http-tool-compat-mode"]',
      '[data-testid="http-tool-compat-scope"]',
      '[data-testid="http-tool-compat-api-key-ids"]',
      '[data-testid="http-tool-compat-save"]',
      '[data-testid="http-tool-compat-restore"]',
    ]) {
      expect(wrapper.get(selector).attributes("disabled")).toBeDefined();
    }

    await wrapper.get('[data-testid="http-tool-compat-save"]').trigger("click");
    await wrapper.get('[data-testid="http-tool-compat-restore"]').trigger("click");
    expect(updateSettings).not.toHaveBeenCalled();
  });

  it("deduplicates selected numeric IDs and rejects unsafe input", async () => {
    getSettings.mockResolvedValue({
      mode: "shadow",
      scope: "selected",
      api_key_ids: [12],
    });
    updateSettings.mockImplementation(async (settings) => settings);

    const wrapper = mount(SettingsHttpToolCompatCard);
    await flushPromises();
    await wrapper
      .get('[data-testid="http-tool-compat-api-key-ids"]')
      .setValue("12, 34\n34");
    await wrapper.get('[data-testid="http-tool-compat-save"]').trigger("click");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith({
      mode: "shadow",
      scope: "selected",
      api_key_ids: [12, 34],
    });

    await wrapper
      .get('[data-testid="http-tool-compat-api-key-ids"]')
      .setValue("1 9007199254740992");
    expect(wrapper.get('[data-testid="http-tool-compat-validation-error"]').text()).toBe(
      "admin.settings.httpToolCompat.invalidApiKeyIds",
    );
    expect(wrapper.get('[data-testid="http-tool-compat-save"]').attributes("disabled")).toBeDefined();
  });

  it("sends an empty ID list for the explicit all scope", async () => {
    getSettings.mockResolvedValue({
      mode: "shadow",
      scope: "selected",
      api_key_ids: [12],
    });
    updateSettings.mockImplementation(async (settings) => settings);

    const wrapper = mount(SettingsHttpToolCompatCard);
    await flushPromises();
    await wrapper.get('[data-testid="http-tool-compat-scope"]').setValue("all");
    await wrapper.get('[data-testid="http-tool-compat-save"]').trigger("click");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith({
      mode: "shadow",
      scope: "all",
      api_key_ids: [],
    });
  });

  it("keeps restore available after load failure and restores safe defaults", async () => {
    getSettings.mockRejectedValue(new Error("unavailable"));
    updateSettings.mockImplementation(async (settings) => settings);

    const wrapper = mount(SettingsHttpToolCompatCard);
    await flushPromises();

    expect(wrapper.get('[data-testid="http-tool-compat-load-failed"]').exists()).toBe(true);
    await wrapper.get('[data-testid="http-tool-compat-restore"]').trigger("click");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith({
      mode: "off",
      scope: "selected",
      api_key_ids: [],
    });
    expect(showError).toHaveBeenCalled();
    expect(showSuccess).toHaveBeenCalledWith("admin.settings.httpToolCompat.restored");
  });

  it("labels drafts and keeps invalid IDs out of requests, including when restoring off", async () => {
    const defaults = { mode: "off", scope: "selected", api_key_ids: [] };
    getSettings.mockResolvedValue(defaults);
    updateSettings.mockResolvedValue(defaults);
    const wrapper = mount(SettingsHttpToolCompatCard);
    await flushPromises();
    await wrapper.get("#http-tool-compat-mode").setValue("on");
    const status = wrapper.get('[role="status"]');
    expect(status.text()).toContain("admin.settings.httpToolCompat.pending");
    const save = wrapper.get('[data-testid="http-tool-compat-save"]');
    for (const input of ["", "0", "-1", "1e4", "not-a-number", Array.from({ length: 101 }, (_, i) => i + 1).join(",")]) {
      await wrapper.get("textarea").setValue(input);
      expect(save.attributes("disabled")).toBeDefined();
      await save.trigger("click");
    }
    expect(updateSettings).not.toHaveBeenCalled();
    await wrapper.get('[data-testid="http-tool-compat-restore"]').trigger("click");
    await flushPromises();
    expect(updateSettings).toHaveBeenCalledWith(defaults);
    expect(status.text()).not.toContain("admin.settings.httpToolCompat.pending");
  });

  it("does not report a successful save or an off state on an unknown server response", async () => {
    getSettings.mockResolvedValueOnce({ mode: "unknown" })
      .mockResolvedValueOnce({ mode: "on", scope: "all", api_key_ids: [] });
    updateSettings.mockRejectedValue(new Error("timeout"));
    const wrapper = mount(SettingsHttpToolCompatCard);
    await flushPromises();
    const status = wrapper.get('[role="status"]');
    expect(status.text()).toContain("admin.settings.httpToolCompat.stateUnknown");
    await wrapper.get('[role="alert"] button').trigger("click");
    await flushPromises();
    expect(wrapper.get('[role="status"]').text()).toContain("admin.settings.httpToolCompat.effective");
    await wrapper.get('[data-testid="http-tool-compat-restore"]').trigger("click");
    await flushPromises();
    expect(wrapper.get('[role="status"]').text()).toContain("admin.settings.httpToolCompat.stateUnknown");
    expect(showSuccess).not.toHaveBeenCalled();
  });
});
