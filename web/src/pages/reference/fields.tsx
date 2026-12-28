import { useState } from "react"
import { Pager, SearchBox } from "@/components/portal"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { useI18n } from "@/i18n"
import { useDebounced } from "@/lib/portal"
import type { Model } from "./examples"

export function Field<T extends string>({ label, value, options, onChange, display = (id) => id }: {
  label: string; value: T; options: readonly T[]; onChange: (value: T) => void; display?: (id: T) => string
}) {
  return <div className="flex min-w-0 flex-1 flex-col gap-1">
    <span className="text-muted-foreground">{label}</span>
    <Select value={value} onValueChange={(next) => onChange(next as T)}>
      <SelectTrigger aria-label={label} className="w-full"><SelectValue placeholder={label}>{display(value)}</SelectValue></SelectTrigger>
      <SelectContent>{options.map((id) => <SelectItem key={id} value={id}>{display(id)}</SelectItem>)}</SelectContent>
    </Select>
  </div>
}

type ModelFieldProps = { label: string; models: Model[]; selected?: Model; onChange: (id: string) => void }

function LargeModelField({ label, models, selected, onChange }: ModelFieldProps) {
  const { t } = useI18n()
  const [filter, setFilter] = useState("")
  const [page, setPage] = useState(0)
  const term = useDebounced(filter.trim().toLowerCase())
  const matches = models.filter((m) => m.id.toLowerCase().includes(term))
  const current = Math.min(page, Math.max(0, Math.ceil(matches.length / 50) - 1))
  const options = matches.slice(50 * current, 50 * current + 50)
  if (selected && !options.includes(selected)) options.unshift(selected)
  return (
    <div className="min-w-0 flex-1 space-y-2">
      <SearchBox value={filter} label={t("reference.search")} onChange={(v) => { setFilter(v); setPage(0) }} />
      {!matches.length && <p>{t("reference.none")}</p>}
      <Pager page={current} total={matches.length} size={50} onPage={setPage} />
      <Field label={label} value={selected?.id ?? ""} options={options.map((m) => m.id)} onChange={onChange} />
    </div>
  )
}

export function ModelField(props: ModelFieldProps) {
  const { label, models, selected, onChange } = props
  if (models.length > 50) return <LargeModelField {...props} />
  return <Field label={label} value={selected?.id ?? ""} options={models.map((m) => m.id)} onChange={onChange} />
}
