import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import LoginView from '@/views/auth/LoginView.vue'

const { getPublicSettingsMock, pushMock, auth, query, requires2FA } = vi.hoisted(() => ({
  getPublicSettingsMock: vi.fn(),
  pushMock: vi.fn(),
  auth: { isAdmin: false, isObserver: false, login: vi.fn(), loginWithPasskey: vi.fn(), login2FA: vi.fn() },
  query: {} as { redirect?: string | string[] },
  requires2FA: vi.fn(() => false)
}))

const publicSettings = {
  registration_enabled: true,
  turnstile_enabled: false,
  turnstile_site_key: '',
  tencent_captcha_enabled: false,
  tencent_captcha_app_id: '',
  aliyun_captcha_enabled: false,
  aliyun_captcha_scene_id: '',
  aliyun_captcha_prefix: '',
  linuxdo_oauth_enabled: false,
  dingtalk_oauth_enabled: false,
  wechat_oauth_enabled: false,
  backend_mode_enabled: false,
  oidc_oauth_enabled: false,
  oidc_oauth_provider_name: 'OIDC',
  github_oauth_enabled: false,
  google_oauth_enabled: false,
  password_reset_enabled: false,
  passkey_enabled: false,
  login_agreement_enabled: false,
  login_agreement_documents: []
}

vi.mock('vue-router', () => ({
  useRouter: () => ({
    push: pushMock,
    currentRoute: { value: { query } }
  })
}))

vi.mock('vue-i18n', () => ({
  createI18n: () => ({
    global: {
      t: (key: string) => key
    }
  }),
  useI18n: () => ({
    t: (key: string) => key
  })
}))

vi.mock('@/stores', () => ({
  useAuthStore: () => auth,
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
    showWarning: vi.fn()
  })
}))

vi.mock('@/api/auth', () => ({
  buildOAuthLoginStartURL: vi.fn(),
  getPublicSettings: (...args: unknown[]) => getPublicSettingsMock(...args),
  isTotp2FARequired: requires2FA,
  isWeChatWebOAuthEnabled: vi.fn(() => false),
  startOAuthLogin: vi.fn()
}))

function mountLogin() {
  return mount(LoginView, {
    global: {
      stubs: {
        AuthLayout: { template: '<div><slot /><slot name="footer" /></div>' },
        DingTalkOAuthSection: true,
        EmailOAuthButtons: true,
        Icon: true,
        LinuxDoOAuthSection: true,
        LoginAgreementPrompt: true,
        OidcOAuthSection: true,
        RouterLink: { template: '<a><slot /></a>' },
        TotpLoginModal: { template: `<button data-test="verify" @click="$emit('verify', '123456')" />`, methods: { setVerifying: vi.fn(), setError: vi.fn() } },
        TurnstileWidget: true,
        WechatOAuthSection: true,
        transition: false
      }
    }
  })
}

describe('LoginView', () => {
  beforeEach(() => {
    getPublicSettingsMock.mockReset()
    pushMock.mockReset()
    delete query.redirect
    Object.assign(auth, { isAdmin: false, isObserver: false })
    auth.login.mockResolvedValue({})
    getPublicSettingsMock.mockResolvedValue(publicSettings)
  })

  it('shows the registration entry when registration is enabled', async () => {
    const wrapper = mountLogin()
    await flushPromises()

    expect(wrapper.text()).toContain('auth.signUp')
  })

  it('hides the registration entry when registration is disabled', async () => {
    getPublicSettingsMock.mockResolvedValueOnce({
      ...publicSettings,
      registration_enabled: false
    })

    const wrapper = mountLogin()
    await flushPromises()

    expect(wrapper.text()).not.toContain('auth.signUp')
  })

  it.each([
    ['admin', undefined, '/admin/dashboard'],
    ['observer', undefined, '/admin/accounts'],
    ['user', undefined, '/dashboard'],
    ['admin', '/admin/upstream-channels?channel_id=7#check', '/admin/upstream-channels?channel_id=7#check'],
    ['observer', ['/one', '/two'], '/admin/accounts'],
    ['admin', '//example.invalid', '/admin/dashboard']
  ] as const)('routes %s after password login with redirect %j', async (role, redirect, path) => {
    auth.isAdmin = role === 'admin'
    auth.isObserver = role === 'observer'
    query.redirect = typeof redirect === 'object' ? [...redirect] : redirect
    const wrapper = mountLogin()
    await flushPromises()
    await wrapper.get('#email').setValue('test@example.org')
    await wrapper.get('#password').setValue('sample-password')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(pushMock).toHaveBeenCalledWith(path)
    wrapper.unmount()
  })

  it('waits for the second factor before choosing the observer home', async () => {
    requires2FA.mockReturnValueOnce(true)
    auth.login.mockResolvedValueOnce({ temp_token: 'test' })
    const wrapper = mountLogin()
    await flushPromises()
    await wrapper.get('#email').setValue('test@example.org')
    await wrapper.get('#password').setValue('sample-password')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(pushMock).not.toHaveBeenCalled()
    auth.isObserver = true
    await wrapper.get('[data-test="verify"]').trigger('click')
    await flushPromises()
    expect(pushMock).toHaveBeenCalledWith('/admin/accounts')
    wrapper.unmount()
  })

  it('uses the same role home after passkey login', async () => {
    vi.stubGlobal('PublicKeyCredential', class {})
    getPublicSettingsMock.mockResolvedValueOnce({ ...publicSettings, passkey_enabled: true })
    auth.isAdmin = true
    const wrapper = mountLogin()
    try {
      await flushPromises()
      await wrapper.findAll('button').find(b => b.text() === 'auth.passkeySignIn')!.trigger('click')
      await flushPromises()
      expect(pushMock).toHaveBeenCalledWith('/admin/dashboard')
    } finally {
      wrapper.unmount()
      vi.unstubAllGlobals()
    }
  })
})
