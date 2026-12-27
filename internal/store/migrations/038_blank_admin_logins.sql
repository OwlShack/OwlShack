-- A repeater with no admin password gave admin to every blank login and saved it, so those admins go.
DELETE FROM repeater_acl WHERE (permissions & 3) = 3 AND EXISTS (SELECT 1 FROM repeater WHERE admin_password = '');
