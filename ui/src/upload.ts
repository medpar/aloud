import { ApiError, refresh } from './api'
import type { Media } from './types'

/** Sends one file and reports how far it is, from 0 to 1. */
export const upload = (file: File, progress?: (n: number) => void, to = '/v1/media') =>
  new Promise<Media>((done, fail) => {
    const x = new XMLHttpRequest()
    x.open('POST', to)
    x.upload.onprogress = (e) => e.lengthComputable && progress?.(e.loaded / e.total)
    x.onerror = () => fail(new ApiError(0, 'network', 'The upload was interrupted.', 'Try again.'))
    x.onload = () => {
      let out: any
      try {
        out = JSON.parse(x.responseText)
      } catch {}
      if (x.status === 200 && out?.id) {
        refresh('/v1/media')
        return done(out)
      }
      fail(new ApiError(x.status, out?.error?.code ?? '', out?.error?.message ?? 'The file could not be uploaded.', out?.error?.fix))
    }
    const body = new FormData()
    body.append('file', file, file.name)
    x.send(body)
  })

export const accept = 'image/jpeg,image/png,image/webp,image/gif,video/mp4,video/quicktime,video/webm,application/pdf'

export const chooseFiles = () =>
  new Promise<File[]>((done) => {
    const f = document.createElement('input')
    f.type = 'file'
    f.multiple = true
    f.accept = accept
    f.onchange = () => done([...(f.files ?? [])])
    f.oncancel = () => done([])
    f.click()
  })
