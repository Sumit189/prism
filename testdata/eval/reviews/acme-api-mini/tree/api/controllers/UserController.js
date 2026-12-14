exports.ping = function (req, res) {
  res.ok();
};

exports.savePreferences = function (req, res) {
  AssistantService.addProfileMemory(req.user, req.body.options, res.ok);
};
