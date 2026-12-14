exports.sendWelcome = function (user, data, cb) {
  if (!data.notificationId) {
    logger.error('missing notificationId for ' + user.id);
  }
  cb(null, data);
};
