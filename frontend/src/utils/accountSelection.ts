interface AccountIDRow {
  id: number
}

interface AccountListPage {
  items: AccountIDRow[]
  total: number
  page?: number
  page_size?: number
  pages?: number
}

type AccountPageFetcher = (
  page: number,
  pageSize: number,
  filters: Record<string, unknown>
) => Promise<AccountListPage>

const SELECT_ALL_PAGE_SIZE = 1000

export async function fetchAllAccountIds(
  fetchPage: AccountPageFetcher,
  filters: Record<string, unknown>
): Promise<number[]> {
  const requestFilters = {
    ...filters,
    lite: '1',
    include_scheduler_score: '0'
  }
  const first = await fetchPage(1, SELECT_ALL_PAGE_SIZE, requestFilters)
  const size = first.page_size ?? SELECT_ALL_PAGE_SIZE
  const pages = Math.max(1, Math.ceil(first.total / size))
  const ids: number[] = []
  if (!Number.isSafeInteger(first.total) || first.total < 0 || !Number.isSafeInteger(size) || size < 1 || size > SELECT_ALL_PAGE_SIZE) {
    throw new Error('账号列表结果不完整')
  }
  for (let page = 1; page <= pages; page++) {
    const result = page === 1 ? first : await fetchPage(page, SELECT_ALL_PAGE_SIZE, requestFilters)
    if (result.total !== first.total || result.page !== undefined && result.page !== page ||
      result.page_size !== undefined && result.page_size !== size || result.pages !== undefined && result.pages !== pages && first.total !== 0 ||
      !Array.isArray(result.items) || result.items.length !== Math.min(size, first.total - ids.length)) {
      throw new Error('账号列表结果不完整')
    }
    ids.push(...result.items.map(account => account.id))
  }
  if (!exactAccountIDs(ids, first.total)) throw new Error('账号列表结果不完整')
  return ids
}

export function exactAccountIDs(ids: unknown, count: number): ids is number[] {
  return Array.isArray(ids) && ids.length === count && new Set(ids).size === count &&
    ids.every(id => Number.isSafeInteger(id) && id > 0)
}
