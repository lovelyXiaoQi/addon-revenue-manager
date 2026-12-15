import { keepPreviousData, queryOptions, useMutation, useQuery, useQueryClient, useSuspenseQuery } from '@tanstack/react-query'

import {
  createPayment,
  deletePayment,
  fetchPayments,
  fetchSettlement,
  fetchYears,
  type PaymentFilter,
  type PaymentPage,
} from '@/api/endpoints/payments'
import { skipReauthCancelled } from '@/api/http'
import { memberKeys } from '@/api/queries/members'
import { overviewKeys } from '@/api/queries/overview'
import { periodKeys } from '@/api/queries/periods'
import type { Payment, PaymentInput, YearSettlement } from '@/types/payments'

export type { PaymentFilter, PaymentPage }

export const paymentKeys = {
  all: ['payments'] as const,
  list: (filter: PaymentFilter) => [...paymentKeys.all, 'list', filter] as const,
  /** 符合条件的全部打款（按别的列排序时用），也挂在打款下面：记一笔、删一笔之后跟着刷新。 */
  everything: (filter: PaymentFilter) => [...paymentKeys.all, 'everything', filter] as const,
  /** 年终结算也挂在打款下面：记一笔、删一笔之后跟着刷新。 */
  settlement: (year: number) => [...paymentKeys.all, 'settlement', year] as const,
  /** 有结算期或打款的年份：记一笔、删一笔、新建结算期之后跟着刷新。 */
  years: () => [...paymentKeys.all, 'years'] as const,
}

export const paymentsQuery = (filter: PaymentFilter = {}) =>
  queryOptions({ queryKey: paymentKeys.list(filter), queryFn: ({ signal }) => fetchPayments(filter, { signal }) })

export const settlementQuery = (year: number) =>
  queryOptions({ queryKey: paymentKeys.settlement(year), queryFn: ({ signal }) => fetchSettlement(year, { signal }) })

/** 有结算期或打款的年份，新的在前（年终结算、打款记录的年份下拉用）。 */
export const yearsQuery = () => queryOptions({ queryKey: paymentKeys.years(), queryFn: ({ signal }) => fetchYears({ signal }) })

export function usePayments(filter: PaymentFilter = {}): PaymentPage {
  return useSuspenseQuery(paymentsQuery(filter)).data
}

/**
 * 翻页用：换页、换筛选条件时先留着上一页（placeholderData），新的一页到了再换，表格不闪成骨架。
 * 返回值里 isPlaceholderData 为 true 时显示的还是上一页。
 */
export function usePaymentPage(filter: PaymentFilter, enabled = true) {
  return useQuery({ ...paymentsQuery(filter), placeholderData: keepPreviousData, enabled })
}

/** 取回全部时一次要多少笔（ledger.ListPayments 的上限）。 */
const ALL_CHUNK = 500

/**
 * 符合条件的全部打款（不分页；按打款日期以外的列排序时用：排的是全部，再在页面上分页）。一次要 500 笔，要到总数为止；
 * 合计用第一次回答的（不受分页影响）。中途有人记了、删了，按编号去重，下次刷新再对齐。
 */
export function useAllPayments(filter: Omit<PaymentFilter, 'limit' | 'offset'>, enabled: boolean) {
  return useQuery({
    queryKey: paymentKeys.everything(filter),
    queryFn: async ({ signal }): Promise<PaymentPage> => {
      const first = await fetchPayments({ ...filter, limit: ALL_CHUNK, offset: 0 }, { signal })
      const byId = new Map(first.items.map((p) => [p.id, p]))
      let offset = first.items.length
      while (offset < first.total) {
        const next = await fetchPayments({ ...filter, limit: ALL_CHUNK, offset }, { signal })
        if (next.items.length === 0) break
        for (const p of next.items) byId.set(p.id, p)
        offset += next.items.length
      }
      return { items: [...byId.values()], total: first.total, totals: first.totals }
    },
    placeholderData: keepPreviousData,
    enabled,
  })
}

/** 一年的年终结算。 */
export function useSettlement(year: number): YearSettlement {
  return useSuspenseQuery(settlementQuery(year)).data
}

/*
 * 写操作。成功后先把受影响的数据刷新完、mutation 才算结束（onSuccess 返回刷新的 Promise），
 * 按钮的「进行中」一直持续到页面上的数字换成新的。
 * 失败时默认由全局弹出服务端的说明；调用方要在界面里就地显示错误的，传 onError 进来，全局就不再重复弹。
 */

type MutationOptions = { onError?: (error: unknown) => void }

/**
 * 打款变了之后要刷新的：打款记录、年终结算和有数据的年份、结余和成员详情、总览的待处理（该打款了）、
 * 结算期（详情里每人这一期的已付、未付是按打款分摊的）。
 */
function refreshAfterPayment(client: ReturnType<typeof useQueryClient>) {
  return Promise.all([
    client.invalidateQueries({ queryKey: paymentKeys.all }),
    client.invalidateQueries({ queryKey: memberKeys.balances() }),
    client.invalidateQueries({ queryKey: memberKeys.details() }),
    client.invalidateQueries({ queryKey: overviewKeys.todos() }),
    client.invalidateQueries({ queryKey: periodKeys.all }),
  ])
}

/** 记一笔打款。 */
export function useCreatePayment(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: PaymentInput): Promise<Payment> => createPayment(input),
    onSuccess: () => refreshAfterPayment(client),
    ...skipReauthCancelled(options.onError),
  })
}

/** 删除一笔打款（审计日志里留下它的内容）。 */
export function useDeletePayment(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => deletePayment(id),
    onSuccess: () => refreshAfterPayment(client),
    ...skipReauthCancelled(options.onError),
  })
}
