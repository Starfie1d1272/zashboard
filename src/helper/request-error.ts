import { ControllerRequestError } from '@/api/http'
import { showNotification } from './notification'

export const getRequestErrorMessage = (error?: unknown): string => {
  switch (error instanceof ControllerRequestError ? error.kind : undefined) {
    case 'node-unreachable':
      return 'latencyNodeUnavailable'
    case 'node-timeout':
      return 'latencyNodeTimeout'
    case 'group-unreachable':
      return 'latencyGroupUnavailable'
    case 'timeout':
      return 'controllerRequestTimeout'
    case 'unauthorized':
      return 'controllerRequestUnauthorized'
    case 'missing':
      return 'controllerRequestMissing'
    case 'invalid':
      return 'controllerRequestInvalid'
    case 'server':
      return 'controllerRequestServer'
    default:
      return 'controllerRequestDisconnected'
  }
}

export const notifyRequestError = (error?: unknown, key?: string) => {
  showNotification({ key, content: getRequestErrorMessage(error), type: 'alert-error' })
}
