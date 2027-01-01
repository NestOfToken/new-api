/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { zodResolver } from '@hookform/resolvers/zod'
import { Add01Icon, Mail01Icon } from '@hugeicons/core-free-icons'
import { HugeiconsIcon } from '@hugeicons/react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { useId, useMemo, useState } from 'react'
import { useFieldArray, useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Dialog } from '@/components/dialog'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { FieldError, FieldGroup } from '@/components/ui/field'
import { getServerErrorMessage } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { getTopUpNotifications, saveTopUpNotifications } from '../api'
import {
  maxNotificationRules,
  notificationSchema,
  type NotificationDraft,
  type NotificationSettings,
} from '../lib/top-up-notifications'
import { TopUpNotificationRule } from './top-up-notification-rule'

export function TopUpNotifications() {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const adminId = useAuthStore((state) => state.auth.user?.id)

  return (
    <>
      <Button size='sm' variant='outline' onClick={() => setOpen(true)}>
        <HugeiconsIcon icon={Mail01Icon} data-icon='inline-start' aria-hidden />
        {t('Top-up notifications')}
      </Button>
      {open && adminId && (
        <NotificationsDialog
          key={adminId}
          adminId={adminId}
          close={() => setOpen(false)}
        />
      )}
    </>
  )
}

function NotificationsDialog(props: { adminId: number; close: () => void }) {
  const { t } = useTranslation()
  const formId = useId()
  const [deleting, setDeleting] = useState<number | null>(null)
  const query = useQuery({
    queryKey: ['top-up-notifications', props.adminId],
    queryFn: getTopUpNotifications,
    gcTime: 0,
    staleTime: Infinity,
    meta: { errorToast: false },
  })
  const save = useMutation({
    mutationFn: saveTopUpNotifications,
    gcTime: 0,
    meta: { errorToast: false },
    onSuccess: () => {
      toast.success(t('Saved successfully'))
      props.close()
    },
  })
  const config = query.data
  const names = useMemo(
    () => new Map(config?.users.map((user) => [user.id, user.username])),
    [config]
  )
  const values = useMemo(
    () =>
      config && {
        version: config.version,
        rules: config.rules.map((rule) => ({
          ...rule,
          emails: rule.emails.join(', '),
          min_amount: String(rule.min_amount),
        })),
      },
    [config]
  )
  const form = useForm<NotificationDraft, unknown, NotificationSettings>({
    resolver: zodResolver(notificationSchema),
    defaultValues: { version: '', rules: [] },
    values,
  })
  const { fields, append, remove } = useFieldArray({
    control: form.control,
    name: 'rules',
  })
  const addRule = (
    <Button
      type='button'
      variant='outline'
      size='sm'
      disabled={save.isPending || fields.length >= maxNotificationRules}
      onClick={() =>
        append({ enabled: true, user_ids: [], emails: '', min_amount: '0' })
      }
    >
      <HugeiconsIcon icon={Add01Icon} data-icon='inline-start' aria-hidden />
      {t('Add rule')}
    </Button>
  )

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !save.isPending) props.close()
      }}
      title={t('Top-up notifications')}
      description={t(
        'Email recipients when a selected user’s top-up is credited. Configure outgoing mail in system settings first.'
      )}
      showCloseButton={!save.isPending}
      footer={
        <>
          {save.isError && (
            <FieldError className='me-auto self-center'>
              {getServerErrorMessage(save.error, t('Save failed'))}
            </FieldError>
          )}
          <Button
            variant='outline'
            disabled={save.isPending}
            onClick={props.close}
          >
            {t('Cancel')}
          </Button>
          <Button
            type='submit'
            form={formId}
            disabled={
              !query.isSuccess || !form.formState.isDirty || save.isPending
            }
          >
            {save.isPending ? t('Saving...') : t('Save changes')}
          </Button>
        </>
      }
    >
      {query.isPending && <LoadingState />}
      {query.isError && (
        <ErrorState
          description={getServerErrorMessage(query.error)}
          onRetry={() => void query.refetch()}
        />
      )}
      {query.isSuccess && (
        <form
          id={formId}
          noValidate
          autoComplete='off'
          onSubmit={form.handleSubmit((values) => save.mutate(values))}
        >
          <FieldGroup>
            {fields.map((field, index) => (
              <TopUpNotificationRule
                key={field.id}
                index={index}
                form={form}
                names={names}
                disabled={save.isPending}
                onDelete={() => setDeleting(index)}
              />
            ))}
            {fields.length === 0 ? (
              <EmptyState
                className='min-h-44'
                title={t('No rules yet')}
                action={addRule}
              />
            ) : (
              <div>{addRule}</div>
            )}
          </FieldGroup>
        </form>
      )}
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(open) => {
          if (!open) setDeleting(null)
        }}
        title={t('Delete rule')}
        desc={t('Save changes to stop sending notifications for this rule.')}
        destructive
        confirmText={t('Delete')}
        handleConfirm={() => {
          if (deleting !== null) remove(deleting)
          setDeleting(null)
        }}
      />
    </Dialog>
  )
}
