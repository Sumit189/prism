exports.handleRequest = function (opts, cb) {
  request.post({ url: process.env.ASSISTANT_URL, json: opts.body }, function (err, res, body) {
    if (err || res.statusCode !== 200) {
      logger.error('Assistant call failed ' + JSON.stringify(body));
      return cb(err || new Error('assistant'));
    }
    cb(null, body);
  });
};

exports.updateMemory = function (user, facts, cb) {
  exports.handleRequest({ body: { user_id: user.id, facts: facts } }, cb);
};
