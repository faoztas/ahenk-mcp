// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package store

import "database/sql"

func (s *Store) DBForTest() *sql.DB { return s.db }
