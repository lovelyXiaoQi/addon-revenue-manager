import { useQuery } from '@tanstack/react-query'
import { useId, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { brandIconSrc } from '@/api/endpoints/brand'
import { errorMessage } from '@/api/http'
import { useBrand, useRemoveBrandIcon, useSaveBrandName, useUploadBrandIcon } from '@/api/queries/brand'
import { notifyChannelsQuery } from '@/api/queries/notify'
import { useAccess } from '@/app/access'
import { BlockError } from '@/components/app/block-boundary'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { StateLine } from '@/components/app/empty-state'
import { PageContent } from '@/components/app/page'
import { Panel, PanelHeader } from '@/components/app/panel'
import { useUnsavedGuard } from '@/components/app/use-unsaved-guard'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { brandNameProblem, feishuKeywordNotice, isDefaultIcon, MAX_BRAND_NAME } from '@/lib/brand'
import { FIELD_INPUT_CLASS, FormField } from '@/pages/account/form-field'
import type { Brand } from '@/types/brand'

import { AccentRow } from './brand-accent'
import { iconProblem } from './brand-file'
import { BrandIcon, IconFileButton } from './brand-parts'

/*
 * 系统 → 团队信息（要 settings.brand）：团队名称、图标、主色。侧栏、浏览器标签、通知标题、身份验证器应用上显示的都是名称和图标；
 * 主色是整个应用的配色（见 brand-accent.tsx）。
 * 改了之后接口回答新的样子，直接换掉缓存，侧栏和标签标题马上跟着变。图标选好就传；恢复默认要确认（传上来的图标会被删掉）。
 */

/**
 * 团队名称：一个框加「保存」；改过没保存时离开页面先问。飞书消息的标题以团队名称开头：有启用中的飞书渠道时，保存前先确认
 * 群机器人的自定义关键词（看得到通知渠道的人才查得到；看不到的照常直接保存）。
 */
function NameForm({ current }: { current: string }) {
  const [name, setName] = useState(current)
  const [base, setBase] = useState(current)
  // 保存了、别处改了：框里换成新的
  if (base !== current) {
    setBase(current)
    setName(current)
  }
  const [problem, setProblem] = useState<string | null>(null)
  const [notice, setNotice] = useState<string | null>(null)
  const can = useAccess()
  const channels = useQuery({ ...notifyChannelsQuery(), enabled: can('notify') })
  const save = useSaveBrandName({
    onError: (error) => {
      setNotice(null)
      setProblem(errorMessage(error, '保存失败'))
    },
  })
  const changed = name.trim() !== current
  useUnsavedGuard({ dirty: changed })

  const commit = () =>
    save.mutate(name.trim(), {
      onSuccess: () => {
        setNotice(null)
        toast.success('团队名称已保存')
      },
    })

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (!changed || save.isPending) return
    const found = brandNameProblem(name)
    if (found) {
      setProblem(found)
      return
    }
    const keyword = feishuKeywordNotice(channels.data, name)
    if (keyword) setNotice(keyword)
    else commit()
  }

  return (
    <form noValidate onSubmit={submit} className="flex flex-col gap-1.5">
      <FormField label="团队名称" error={problem}>
        {(aria) => (
          <div className="flex flex-wrap items-center gap-2">
            <Input
              {...aria}
              value={name}
              autoComplete="organization"
              maxLength={MAX_BRAND_NAME * 2}
              readOnly={save.isPending}
              onChange={(event) => {
                setName(event.target.value)
                if (problem) setProblem(null)
              }}
              className={`${FIELD_INPUT_CLASS} min-w-0 flex-1 sm:max-w-xs`}
            />
            <Button type="submit" variant="primary" disabled={!changed} loading={save.isPending}>
              保存
            </Button>
          </div>
        )}
      </FormField>
      <ConfirmDialog
        open={notice !== null}
        title="保存团队名称"
        consequence={notice ?? ''}
        confirmLabel="保存"
        pending={save.isPending}
        onConfirm={commit}
        onCancel={() => setNotice(null)}
      />
    </form>
  )
}

/** 图标：现在的样子、换一个（选好就传）、恢复默认。 */
function IconRow({ brand }: { brand: Brand }) {
  const labelId = useId()
  const [problem, setProblem] = useState<string | null>(null)
  const [checking, setChecking] = useState(false)
  const [confirming, setConfirming] = useState(false)
  const [removeProblem, setRemoveProblem] = useState<string | null>(null)
  const upload = useUploadBrandIcon({
    onError: (error) => setProblem(errorMessage(error, '上传失败')),
  })
  const remove = useRemoveBrandIcon({ onError: (error) => setRemoveProblem(errorMessage(error, '恢复默认失败')) })
  const custom = !isDefaultIcon(brand.icon_version)

  const choose = (file: File) => {
    setProblem(null)
    setChecking(true)
    void iconProblem(file).then((found) => {
      setChecking(false)
      if (found) {
        setProblem(found)
        return
      }
      upload.mutate(file, { onSuccess: () => toast.success('图标已更换') })
    })
  }

  return (
    <fieldset aria-labelledby={labelId} className="flex min-w-0 flex-col gap-1.5">
      <legend id={labelId} className="mb-1.5 text-sm font-medium text-ink">
        图标
      </legend>
      <div className="flex flex-wrap items-center gap-3">
        <BrandIcon src={brandIconSrc(brand.icon_version)} className="size-16" />
        <div className="flex flex-wrap items-center gap-2">
          <IconFileButton onFile={choose} loading={checking || upload.isPending} describedBy={labelId}>
            上传图标
          </IconFileButton>
          <Button
            size="sm"
            variant="ghost"
            disabled={!custom || remove.isPending}
            onClick={() => {
              setRemoveProblem(null)
              setConfirming(true)
            }}
          >
            恢复默认
          </Button>
        </div>
      </div>
      {problem && (
        <p role="alert" className="text-xs text-bad">
          {problem}
        </p>
      )}
      <ConfirmDialog
        open={confirming}
        title="恢复默认图标"
        consequence="上传的图标会被删除。"
        confirmLabel="恢复默认"
        danger
        pending={remove.isPending}
        error={removeProblem}
        onConfirm={() =>
          remove.mutate(undefined, {
            onSuccess: () => {
              setConfirming(false)
              toast.success('已恢复默认图标')
            },
          })
        }
        onCancel={() => setConfirming(false)}
      />
    </fieldset>
  )
}

/** 系统 → 团队信息。 */
export function BrandPage() {
  const { brand, ready, loaded, error, retry, retrying } = useBrand()
  return (
    <PageContent className="max-w-[48rem]">
      <Panel>
        <PanelHeader title="团队信息" />
        {!ready ? (
          <StateLine kind="loading">正在读取团队信息…</StateLine>
        ) : !loaded ? (
          <BlockError what="团队信息" error={error} onRetry={retry} retrying={retrying} />
        ) : (
          <div className="flex flex-col gap-5 px-(--panel-x) py-4">
            <NameForm current={brand.name} />
            <IconRow brand={brand} />
            <AccentRow saved={brand.accent ?? ''} />
          </div>
        )}
      </Panel>
    </PageContent>
  )
}
