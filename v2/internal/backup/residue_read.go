package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

func readResidueReceipt(ctx context.Context, parent *retainedDirectory, name string) (residueReceipt, os.FileInfo, error) {
	if ctx == nil || parent == nil || parent.root == nil {
		return residueReceipt{}, nil, errors.New("backup: invalid residue receipt read")
	}
	_, ok := parseResidueReceiptName(name)
	if !ok {
		return residueReceipt{}, nil, errors.New("backup: invalid residue receipt filename")
	}
	file, info, err := openRootRegularFile(parent, name)
	if err != nil {
		return residueReceipt{}, nil, err
	}
	if info.Size() > maxResidueReceiptBytes {
		_ = file.Close()
		return residueReceipt{}, nil, errors.New("backup: residue receipt exceeds size limit")
	}
	var encoded bytes.Buffer
	_, readErr := copyContext(ctx, &encoded, io.LimitReader(file, maxResidueReceiptBytes+1))
	stableErr := verifyOpenedRootFile(parent, name, file, info)
	closeErr := file.Close()
	if err := errors.Join(readErr, stableErr, closeErr); err != nil {
		return residueReceipt{}, nil, err
	}
	if encoded.Len() > maxResidueReceiptBytes {
		return residueReceipt{}, nil, errors.New("backup: residue receipt exceeds size limit")
	}
	receipt, err := decodeResidueReceipt(ctx, name, encoded.Bytes())
	return receipt, info, err
}

func readLockedResidueReceipt(
	ctx context.Context,
	file *os.File,
	name string,
) (residueReceipt, os.FileInfo, error) {
	if ctx == nil || file == nil {
		return residueReceipt{}, nil, errors.New("backup: invalid locked residue receipt read")
	}
	info, err := file.Stat()
	if err != nil {
		return residueReceipt{}, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxResidueReceiptBytes {
		return residueReceipt{}, nil, errors.New("backup: invalid locked residue receipt")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return residueReceipt{}, nil, err
	}
	var encoded bytes.Buffer
	if _, err := copyContext(ctx, &encoded, io.LimitReader(file, maxResidueReceiptBytes+1)); err != nil {
		return residueReceipt{}, nil, err
	}
	if encoded.Len() > maxResidueReceiptBytes {
		return residueReceipt{}, nil, errors.New("backup: residue receipt exceeds size limit")
	}
	receipt, err := decodeResidueReceipt(ctx, name, encoded.Bytes())
	return receipt, info, err
}

func readLockedResidueBinding(
	ctx context.Context,
	file *os.File,
	receipt residueReceipt,
) (residueBinding, os.FileInfo, error) {
	if ctx == nil || file == nil {
		return residueBinding{}, nil, errors.New("backup: invalid locked residue identity-binding read")
	}
	info, err := file.Stat()
	if err != nil {
		return residueBinding{}, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxResidueBindingBytes {
		return residueBinding{}, nil, errors.New("backup: invalid locked residue identity binding")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return residueBinding{}, nil, err
	}
	var encoded bytes.Buffer
	if _, err := copyContext(ctx, &encoded, io.LimitReader(file, maxResidueBindingBytes+1)); err != nil {
		return residueBinding{}, nil, err
	}
	if encoded.Len() > maxResidueBindingBytes {
		return residueBinding{}, nil, errors.New("backup: residue identity binding exceeds size limit")
	}
	binding, err := decodeResidueBinding(ctx, encoded.Bytes(), receipt)
	return binding, info, err
}

func decodeResidueReceipt(ctx context.Context, name string, encoded []byte) (residueReceipt, error) {
	id, ok := parseResidueReceiptName(name)
	if !ok {
		return residueReceipt{}, errors.New("backup: invalid residue receipt filename")
	}
	if err := rejectDuplicateJSONFields(ctx, encoded); err != nil {
		return residueReceipt{}, fmt.Errorf("backup: invalid residue receipt JSON: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var receipt residueReceipt
	if err := decoder.Decode(&receipt); err != nil {
		return residueReceipt{}, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return residueReceipt{}, errors.New("backup: residue receipt has trailing JSON")
	}
	if err := validateResidueReceipt(receipt); err != nil {
		return residueReceipt{}, err
	}
	if receipt.ID != id {
		return residueReceipt{}, errors.New("backup: receipt ID differs from its filename")
	}
	canonical, err := json.Marshal(receipt)
	if err != nil {
		return residueReceipt{}, err
	}
	canonical = append(canonical, '\n')
	if !bytes.Equal(encoded, canonical) {
		return residueReceipt{}, errors.New("backup: residue receipt is not canonical")
	}
	return receipt, nil
}

func readResidueBinding(
	ctx context.Context,
	parent *retainedDirectory,
	receipt residueReceipt,
) (binding residueBinding, info os.FileInfo, exists bool, resultErr error) {
	if ctx == nil || parent == nil || parent.root == nil {
		return residueBinding{}, nil, false, errors.New("backup: invalid residue identity binding read")
	}
	name := residueBindingName(receipt.ID)
	entry, err := parent.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return residueBinding{}, nil, false, nil
	}
	if err != nil {
		return residueBinding{}, nil, false, err
	}
	if entry.Mode()&os.ModeSymlink != 0 || !entry.Mode().IsRegular() || entry.Size() > maxResidueBindingBytes {
		return residueBinding{}, entry, true, errors.New("backup: invalid residue identity binding file")
	}
	file, opened, err := openRootRegularFile(parent, name)
	if err != nil {
		return residueBinding{}, entry, true, err
	}
	defer func() { resultErr = errors.Join(resultErr, file.Close()) }()
	if !os.SameFile(entry, opened) || opened.Size() > maxResidueBindingBytes {
		return residueBinding{}, opened, true, errors.New("backup: residue identity binding changed while opening")
	}
	var encoded bytes.Buffer
	if _, err := copyContext(ctx, &encoded, io.LimitReader(file, maxResidueBindingBytes+1)); err != nil {
		return residueBinding{}, opened, true, err
	}
	if encoded.Len() > maxResidueBindingBytes {
		return residueBinding{}, opened, true, errors.New("backup: residue identity binding exceeds size limit")
	}
	if err := verifyOpenedRootFile(parent, name, file, opened); err != nil {
		return residueBinding{}, opened, true, err
	}
	binding, err = decodeResidueBinding(ctx, encoded.Bytes(), receipt)
	return binding, opened, true, err
}

func decodeResidueBinding(ctx context.Context, encoded []byte, receipt residueReceipt) (residueBinding, error) {
	if err := rejectDuplicateJSONFields(ctx, encoded); err != nil {
		return residueBinding{}, fmt.Errorf("backup: invalid residue identity binding JSON: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var binding residueBinding
	if err := decoder.Decode(&binding); err != nil {
		return residueBinding{}, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return residueBinding{}, errors.New("backup: residue identity binding has trailing JSON")
	}
	if err := validateResidueBinding(binding, receipt); err != nil {
		return residueBinding{}, err
	}
	canonical, err := json.Marshal(binding)
	if err != nil {
		return residueBinding{}, err
	}
	canonical = append(canonical, '\n')
	if !bytes.Equal(encoded, canonical) {
		return residueBinding{}, errors.New("backup: residue identity binding is not canonical")
	}
	return binding, nil
}

func readStandaloneResidueBinding(
	ctx context.Context,
	parent *retainedDirectory,
	name string,
) (residueBinding, residueReceipt, os.FileInfo, error) {
	if ctx == nil || parent == nil || parent.root == nil {
		return residueBinding{}, residueReceipt{}, nil, errors.New("backup: invalid standalone residue binding read")
	}
	id, ok := parseResidueBindingName(name)
	if !ok {
		return residueBinding{}, residueReceipt{}, nil, errors.New("backup: invalid standalone residue binding filename")
	}
	file, info, err := openRootRegularFile(parent, name)
	if err != nil {
		return residueBinding{}, residueReceipt{}, nil, err
	}
	if info.Size() > maxResidueBindingBytes {
		_ = file.Close()
		return residueBinding{}, residueReceipt{}, nil, errors.New("backup: standalone residue binding exceeds size limit")
	}
	var encoded bytes.Buffer
	_, readErr := copyContext(ctx, &encoded, io.LimitReader(file, maxResidueBindingBytes+1))
	stableErr := verifyOpenedRootFile(parent, name, file, info)
	closeErr := file.Close()
	if err := errors.Join(readErr, stableErr, closeErr); err != nil {
		return residueBinding{}, residueReceipt{}, nil, err
	}
	if encoded.Len() > maxResidueBindingBytes {
		return residueBinding{}, residueReceipt{}, nil, errors.New("backup: standalone residue binding exceeds size limit")
	}
	if err := rejectDuplicateJSONFields(ctx, encoded.Bytes()); err != nil {
		return residueBinding{}, residueReceipt{}, nil, fmt.Errorf("backup: invalid standalone residue binding JSON: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded.Bytes()))
	decoder.DisallowUnknownFields()
	var binding residueBinding
	if err := decoder.Decode(&binding); err != nil {
		return residueBinding{}, residueReceipt{}, nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return residueBinding{}, residueReceipt{}, nil, errors.New("backup: standalone residue binding has trailing JSON")
	}
	receipt := residueReceipt{
		Version: residueReceiptVersion, ID: binding.ID, Revision: binding.ReceiptRevision,
		ParentIdentity: binding.ParentIdentity, Kind: binding.Kind,
		StagingName: binding.StagingName, DestinationName: binding.DestinationName,
	}
	if binding.ID != id {
		return residueBinding{}, residueReceipt{}, nil, errors.New("backup: standalone binding ID differs from its filename")
	}
	if err := validateResidueReceipt(receipt); err != nil {
		return residueBinding{}, residueReceipt{}, nil, err
	}
	if err := validateResidueBinding(binding, receipt); err != nil {
		return residueBinding{}, residueReceipt{}, nil, err
	}
	canonical, err := json.Marshal(binding)
	if err != nil {
		return residueBinding{}, residueReceipt{}, nil, err
	}
	canonical = append(canonical, '\n')
	if !bytes.Equal(encoded.Bytes(), canonical) {
		return residueBinding{}, residueReceipt{}, nil, errors.New("backup: standalone residue binding is not canonical")
	}
	return binding, receipt, info, nil
}

func openAndLockResidueReceipt(parent *retainedDirectory, name string, expected os.FileInfo) (*os.File, error) {
	return openAndLockResidueFile(parent, name, expected)
}

func openAndLockResidueFile(parent *retainedDirectory, name string, expected os.FileInfo) (*os.File, error) {
	file, err := openResidueMutationFile(parent, name, expected)
	if err != nil {
		return nil, err
	}
	fail := func(cause error) (*os.File, error) {
		_ = file.Close()
		return nil, cause
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(opened, expected) {
		if err != nil {
			return fail(err)
		}
		return fail(ErrResidueConflict)
	}
	if err := lockResidueFile(file, true); err != nil {
		return fail(err)
	}
	current, err := parent.root.Lstat(name)
	if err != nil || current.Mode()&os.ModeSymlink != 0 || !current.Mode().IsRegular() ||
		!os.SameFile(opened, current) {
		_ = unlockResidueFile(file)
		if err != nil {
			return fail(err)
		}
		return fail(ErrResidueConflict)
	}
	return file, nil
}
