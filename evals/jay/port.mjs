// The browser service always listens on 9400. Several copies on one computer
// each need their own port. The service itself stays unchanged.
import { Server } from 'node:net'
const listen = Server.prototype.listen
Server.prototype.listen = function (port, ...rest) {
  return port === 9400 ? listen.call(this, { port: Number(process.env.JAY_PORT), host: '127.0.0.1' }, ...rest) : listen.call(this, port, ...rest)
}
