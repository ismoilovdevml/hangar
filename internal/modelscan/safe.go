package modelscan

import "strings"

// safe are the imports a checkpoint of tensors and arrays needs: what
// PyTorch's weights_only loader accepts, plus NumPy's array and the
// builtin containers. Calling any of them builds data; none runs a command,
// reads a file or evaluates code.
var safe = map[string]bool{
	"collections.OrderedDict": true, "collections.defaultdict": true, "collections.Counter": true,
	"torch._utils._rebuild_tensor": true, "torch._utils._rebuild_tensor_v2": true, "torch._utils._rebuild_tensor_v3": true,
	"torch._utils._rebuild_parameter": true, "torch._utils._rebuild_parameter_with_state": true,
	"torch._utils._rebuild_qtensor": true, "torch._utils._rebuild_sparse_tensor": true, "torch._utils._rebuild_nested_tensor": true,
	"torch._utils._rebuild_meta_tensor_no_storage": true, "torch._utils._rebuild_wrapper_subclass": true,
	"torch._utils._rebuild_device_tensor_from_numpy": true, "torch._tensor._rebuild_from_type_v2": true,
	"torch.storage.TypedStorage": true, "torch.storage.UntypedStorage": true, "torch.storage._TypedStorage": true,
	"torch.Size": true, "torch.device": true, "torch.nn.parameter.Parameter": true, "torch.Tensor": true,
	"torch.per_tensor_affine": true, "torch.per_channel_affine": true,
	"numpy.core.multiarray._reconstruct": true, "numpy._core.multiarray._reconstruct": true,
	"numpy.core.multiarray.scalar": true, "numpy._core.multiarray.scalar": true,
	"numpy.ndarray": true, "numpy.dtype": true,
	"_codecs.encode":         true,
	"copyreg._reconstructor": true, "copy_reg._reconstructor": true,
}

// safeBuiltins are the builtins that only build values.
var safeBuiltins = map[string]bool{
	"set": true, "frozenset": true, "slice": true, "complex": true, "int": true, "float": true, "bool": true,
	"bytes": true, "bytearray": true, "str": true, "list": true, "dict": true, "tuple": true, "range": true, "object": true,
}

// safeTorchTypes are torch's dtypes and storage classes, by name.
var safeTorchTypes = map[string]bool{
	"float16": true, "float32": true, "float64": true, "bfloat16": true, "half": true, "float": true, "double": true,
	"int8": true, "int16": true, "int32": true, "int64": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"short": true, "int": true, "long": true, "bool": true, "complex32": true, "complex64": true, "complex128": true,
	"cfloat": true, "cdouble": true, "chalf": true, "qint8": true, "quint8": true, "qint32": true, "quint4x2": true,
	"float8_e4m3fn": true, "float8_e5m2": true, "float8_e4m3fnuz": true, "float8_e5m2fnuz": true,
}

func safeGlobal(g string) bool {
	if safe[g] {
		return true
	}
	// The module is everything up to the last dot.
	i := strings.LastIndex(g, ".")
	if i <= 0 {
		return false
	}
	mod, name := g[:i], g[i+1:]
	switch mod {
	case "builtins", "__builtin__":
		return safeBuiltins[name]
	case "torch":
		return safeTorchTypes[name] || strings.HasSuffix(name, "Storage")
	}
	return false
}
