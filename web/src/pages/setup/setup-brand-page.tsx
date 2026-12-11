import { useId, useState } from 'react'
import type * as React from 'react'
import { Navigate, useLocation, useNavigate } from 'react-router'

import { brandIconSrc } from '@/api/endpoints/brand'
import { errorMessage, isApiError } from '@/api/http'
import { usePrincipal } from '@/api/queries/auth'
import { useBrand, useSaveBrandName, useUploadBrandIcon } from '@/api/queries/brand'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { brandNameProblem, MAX_BRAND_NAME, nameErrorField } from '@/lib/brand'
import { FIELD_INPUT_CLASS, FormError, FormField } from '@/pages/account/form-field'
import { iconProblem } from '@/pages/system/brand-file'
import { BrandIcon, IconFileButton } from '@/pages/system/brand-parts'

import { SetupLayout } from './setup-layout'
import { pendingSetup, returnPath, setupPath, type SetupState, type SetupStep } from './setup-model'
import { useBrandSetup } from './use-brand-setup'

type Problems = { name?: string; icon?: string; form?: string }

/**
 * 选好、还没传的图标：文件和它的预览。预览读成 data: 地址——内容安全策略的 img-src 允许 data:、不允许 blob:
 * （internal/api/security.go），用 URL.createObjectURL 的话正式环境里预览是空的。读完之前、读不出来时没有预览。
 */
function useChosenIcon() {
  const [chosen, setChosen] = useState<{ file: File; preview: string | null } | null>(null)
  const setFile = (file: File | null) => {
    if (!file) {
      setChosen(null)
      return
    }
    setChosen({ file, preview: null })
    const reader = new FileReader()
    reader.addEventListener(
      'load',
      () => {
        const url = reader.result
        // 读完的时候还是这个文件才用（期间又换了、清掉了就不管）
        setChosen((current) => (current?.file === file && typeof url === 'string' ? { file, preview: url } : current))
      },
      { once: true },
    )
    reader.readAsDataURL(file)
  }
  return { file: chosen?.file ?? null, preview: chosen?.preview ?? null, setFile }
}

function SetupBrand() {
  const { user } = usePrincipal()
  const brandSetup = useBrandSetup()
  const { brand } = useBrand()
  const location = useLocation()
  const navigate = useNavigate()
  const from = returnPath(location.state)
  const state: SetupState = { from }
  // 团队信息取到之后判断一次：填好之后就不该再被这里送走
  const [arrival, setArrival] = useState<SetupStep | null | undefined>(undefined)
  if (arrival === undefined && brandSetup.ready) setArrival(pendingSetup(user, brandSetup))

  const iconHint = useId()
  const [name, setName] = useState('')
  const icon = useChosenIcon()
  const [problems, setProblems] = useState<Problems>({})
  const [checking, setChecking] = useState(false)
  // 两个请求的错误各落各的：改名称的校验错误在名称框（别的在按钮上面），传图标的一律在图标框
  const saveName = useSaveBrandName({
    onError: (error) => {
      const message = errorMessage(error, '保存失败')
      setProblems(isApiError(error) && nameErrorField(error.status) === 'name' ? { name: message } : { form: message })
    },
  })
  const upload = useUploadBrandIcon({ onError: (error) => setProblems({ icon: errorMessage(error, '上传失败') }) })
  const pending = saveName.isPending || upload.isPending

  if (arrival === undefined) return null
  if (arrival !== 'brand') return <Navigate to={arrival ? setupPath(arrival) : from} replace state={state} />

  const choose = (file: File) => {
    setChecking(true)
    void iconProblem(file).then((problem) => {
      setChecking(false)
      setProblems((p) => ({ ...p, icon: problem ?? undefined }))
      if (!problem) icon.setFile(file)
    })
  }

  const submit = async (event: React.FormEvent) => {
    event.preventDefault()
    if (pending) return
    const problem = brandNameProblem(name)
    if (problem) {
      setProblems({ name: problem })
      return
    }
    setProblems({})
    try {
      await saveName.mutateAsync(name.trim())
      if (icon.file) await upload.mutateAsync(icon.file)
    } catch {
      // 错误已经落到对应的框（见上面两个 onError）
      return
    }
    navigate(from, { replace: true })
  }

  return (
    <form noValidate className="flex flex-col gap-4" onSubmit={(event) => void submit(event)}>
      <FormField label="团队名称" error={problems.name}>
        {(aria) => (
          <Input
            {...aria}
            value={name}
            autoFocus
            autoComplete="organization"
            maxLength={MAX_BRAND_NAME * 2}
            readOnly={pending}
            onChange={(event) => {
              setName(event.target.value)
              if (problems.name) setProblems((p) => ({ ...p, name: undefined }))
            }}
            className={FIELD_INPUT_CLASS}
          />
        )}
      </FormField>
      <div className="flex flex-col gap-1.5">
        <span id={iconHint} className="text-sm font-medium text-ink">
          图标<span className="font-normal text-ink3">（可选）</span>
        </span>
        <div className="flex items-center gap-3">
          <BrandIcon src={icon.preview ?? brandIconSrc(brand.icon_version)} className="size-14" />
          <IconFileButton onFile={choose} disabled={pending} loading={checking} describedBy={iconHint}>
            {icon.file ? '重新选择' : '选择文件'}
          </IconFileButton>
          {icon.file && (
            <Button type="button" size="sm" variant="ghost" disabled={pending} onClick={() => icon.setFile(null)}>
              移除
            </Button>
          )}
        </div>
        {problems.icon && (
          <p role="alert" className="text-xs text-bad">
            {problems.icon}
          </p>
        )}
      </div>
      <FormError message={problems.form ?? null} className="[&>p]:mb-0" />
      <Button type="submit" variant="primary" loading={pending} className="self-end">
        完成
      </Button>
    </form>
  )
}

/** 团队信息：能改团队信息的人、团队名称还没设过时，在改密码、设置双因素身份认证之后先填这一步。 */
export function SetupBrandPage() {
  return (
    <SetupLayout>
      <SetupBrand />
    </SetupLayout>
  )
}
