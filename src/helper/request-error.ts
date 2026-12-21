import { showNotification } from './notification'

export const getRequestErrorMessage = (error?: unknown): string => {
  void error
  return 'Controller request failed; reopen panel if disconnected'
}

export const notifyRequestError = (error?: unknown, key?: string) => {
  showNotification({ key, content: getRequestErrorMessage(error), type: 'alert-error' })
}
