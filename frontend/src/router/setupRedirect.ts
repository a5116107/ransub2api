export function resolveCompletedSetupRedirectPath(
  isAuthenticated: boolean,
  isAdmin: boolean,
  isObserver = false
): string {
  if (!isAuthenticated) {
    return '/login'
  }

  return signedInHome(isAdmin, isObserver)
}

export function signedInHome(isAdmin: boolean, isObserver: boolean): string {
  if (isAdmin) return '/admin/dashboard'
  return isObserver ? '/admin/accounts' : '/dashboard'
}
